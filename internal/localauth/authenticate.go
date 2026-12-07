// Package localauth verifies locally managed password credentials against the
// user_credentials store and resolves a successful verification to a group
// identity. It is the authentication decision core for system-owned accounts
// that do not rely on an external OIDC provider.
//
// This increment is deliberately read-only: it answers "may this credential
// authenticate right now?" without mutating lockout counters. Enforcing and
// advancing failed-attempt lockout, edge rate limiting, local token issuance,
// and the HTTP login surface land in the following increment, where the
// authentication-audit design decision is made once (the existing audit_events
// table requires a non-null acting principal and cannot record anonymous login
// attempts without a schema change).
package localauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

var (
	// ErrInvalidCredentials reports a login that must not succeed for any
	// reason that should not confirm or deny account existence: unknown user,
	// unknown tenant, no password credential, or a wrong password.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrAccountDisabled reports a user or credential that exists but may not
	// authenticate: a frozen/departed user or a disabled credential.
	ErrAccountDisabled = errors.New("account disabled")
	// ErrAccountLocked reports a credential whose temporary lockout window has
	// not yet elapsed. The password is not checked while locked.
	ErrAccountLocked = errors.New("account locked")
	// ErrCredentialUnavailable reports that a stored credential cannot be
	// evaluated (for example a malformed digest). It is a server-side condition,
	// not a wrong password, and must surface as a service-unavailable outcome.
	ErrCredentialUnavailable = errors.New("credential unavailable")
)

// AuthenticatedIdentity is the resolved group identity of a successful local
// authentication. It carries only what an authentication adapter needs to mint
// a session; it is never built from request fields.
type AuthenticatedIdentity struct {
	TenantID         string
	UserID           string
	GlobalEmployeeNo string
	DisplayName      string
}

type beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// Service verifies local password credentials. DB supplies transactions; Now is
// injectable for deterministic lock-window tests and defaults to UTC wall time.
type Service struct {
	DB  beginner
	Now func() time.Time
}

func (s Service) currentTime() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Authenticate resolves a tenant-scoped username/password login. It performs a
// single consistent read of the user and its password credential, rejects
// disabled users and credentials, honors an unexpired lockout window before any
// password work, and verifies the password in constant time via the shared
// hashing primitive. It never writes; lockout counters are advanced by the
// login-surface increment.
func (s Service) Authenticate(ctx context.Context, tenantID, globalEmployeeNo, password string) (AuthenticatedIdentity, error) {
	if s.DB == nil || tenantID == "" || globalEmployeeNo == "" || password == "" {
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
	if len(password) > credential.MaxPasswordBytes {
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return AuthenticatedIdentity{}, err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	var userID, userStatus, employeeNo, displayName string
	var secretHash, credentialStatus *string
	var lockedUntil *time.Time
	err = tx.QueryRow(ctx, `
SELECT u.id, u.status, u.global_employee_no, u.display_name,
       c.secret_hash, c.status, c.locked_until
FROM users u
LEFT JOIN user_credentials c
  ON c.tenant_id=u.tenant_id AND c.user_id=u.id AND c.kind='password'
WHERE u.tenant_id=$1 AND u.global_employee_no=$2`, tenantID, globalEmployeeNo).
		Scan(&userID, &userStatus, &employeeNo, &displayName, &secretHash, &credentialStatus, &lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
	if err != nil {
		return AuthenticatedIdentity{}, err
	}
	if userStatus != "active" {
		return AuthenticatedIdentity{}, ErrAccountDisabled
	}
	if secretHash == nil || credentialStatus == nil {
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
	if *credentialStatus != "active" {
		return AuthenticatedIdentity{}, ErrAccountDisabled
	}
	if lockedUntil != nil && lockedUntil.After(at) {
		return AuthenticatedIdentity{}, ErrAccountLocked
	}
	ok, verifyErr := credential.VerifyPassword(password, *secretHash)
	if verifyErr != nil {
		return AuthenticatedIdentity{}, fmt.Errorf("%w: %v", ErrCredentialUnavailable, verifyErr)
	}
	if !ok {
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
	if err := tx.Commit(ctx); err != nil {
		return AuthenticatedIdentity{}, err
	}
	return AuthenticatedIdentity{
		TenantID:         tenantID,
		UserID:           userID,
		GlobalEmployeeNo: employeeNo,
		DisplayName:      displayName,
	}, nil
}