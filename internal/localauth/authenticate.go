// Package localauth verifies locally managed password credentials against the
// user_credentials store and resolves a successful verification to a group
// identity. It is the authentication decision core for system-owned accounts
// that do not rely on an external OIDC provider.
//
// Authenticate is deliberately read-only: it answers "may this credential
// authenticate right now?" without mutating lockout counters. Login is the
// stateful counterpart: it verifies the same credential, then advances the
// failed-attempt counter on a wrong password, applies a temporary lockout when
// the counter reaches the configured threshold, and clears the counter on a
// successful login — all inside one transaction that holds a row lock so
// concurrent attempts serialize and cannot lose updates.
//
// Still out of scope for this increment: edge rate limiting, local token
// issuance, and the HTTP login surface. Those land in the following increment,
// where the authentication-audit design decision is made once (the existing
// audit_events table requires a non-null acting principal and cannot record
// anonymous login attempts without a schema change). The lockout counter is
// security telemetry / rate-limit state, not a business write, and is therefore
// not recorded in audit_events; that judgment is flagged for security review.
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

// Default lockout policy applied when the Service leaves the corresponding
// field unset. Five failures then a 15-minute lock is a conservative baseline
// for a system-owned account store.
const (
	defaultMaxFailedAttempts = 5
	defaultLockDuration      = 15 * time.Minute
)

// Service verifies local password credentials. DB supplies transactions; Now is
// injectable for deterministic lock-window tests and defaults to UTC wall time.
// MaxFailedAttempts and LockDuration configure the lockout state machine used
// by Login; zero values fall back to the defaults above. Authenticate ignores
// them and stays read-only.
type Service struct {
	DB               beginner
	Now              func() time.Time
	MaxFailedAttempts int
	LockDuration      time.Duration
}

func (s Service) currentTime() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s Service) maxFailedAttempts() int {
	if s.MaxFailedAttempts > 0 {
		return s.MaxFailedAttempts
	}
	return defaultMaxFailedAttempts
}

func (s Service) lockDuration() time.Duration {
	if s.LockDuration > 0 {
		return s.LockDuration
	}
	return defaultLockDuration
}

// credentialLookup is the row-shaped result of a single tenant-scoped read of a
// user and its password credential (joined LEFT, so a missing credential is a
// present row with nil credential fields rather than no row).
type credentialLookup struct {
	found            bool
	userID           string
	employeeNo       string
	displayName      string
	userStatus       string
	secretHash       *string
	credentialStatus *string
	lockedUntil      *time.Time
}

// decision is the outcome of evaluating a credential lookup against a password
// at a point in time. It is shared by the read-only Authenticate path and the
// stateful Login path so both agree on the ordering of checks.
type decision int

const (
	decisionUnknown     decision = iota // no user, or no password credential
	decisionWrongPassword                // user + active credential, password does not verify
	decisionDisabled                     // user or credential is not active
	decisionLocked                       // lockout window has not elapsed
	decisionUnavailable                  // stored credential could not be evaluated
	decisionOK                           // password verified
)

// loadCredential performs the single consistent read shared by both paths. When
// lock is true it appends FOR UPDATE OF u, holding a row lock on the user for
// the remainder of the caller's transaction. That serializes concurrent login
// attempts for the same user (a second attempt blocks until the first commits),
// which is the lock-then-recheck guarantee. The credential row itself is the
// nullable side of the LEFT JOIN and cannot be a FOR UPDATE target; it does not
// need to be, because the failed_attempts increment in Login is an atomic
// UPDATE that PostgreSQL re-evaluates against the latest committed row after
// acquiring the row lock, so concurrent counters cannot lose updates.
func (s Service) loadCredential(ctx context.Context, tx pgx.Tx, tenantID, globalEmployeeNo string, lock bool) (credentialLookup, error) {
	query := `
SELECT u.id, u.status, u.global_employee_no, u.display_name,
       c.secret_hash, c.status, c.locked_until
FROM users u
LEFT JOIN user_credentials c
  ON c.tenant_id=u.tenant_id AND c.user_id=u.id AND c.kind='password'
WHERE u.tenant_id=$1 AND u.global_employee_no=$2`
	if lock {
		query += " FOR UPDATE OF u"
	}
	var l credentialLookup
	err := tx.QueryRow(ctx, query, tenantID, globalEmployeeNo).
		Scan(&l.userID, &l.userStatus, &l.employeeNo, &l.displayName, &l.secretHash, &l.credentialStatus, &l.lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialLookup{}, nil
	}
	if err != nil {
		return credentialLookup{}, err
	}
	l.found = true
	return l, nil
}

// evaluate applies the shared authorization ordering: existence, user status,
// credential presence, credential status, lockout window, then constant-time
// password verification. It returns a decision plus an error only for the
// Unavailable case (a stored credential that cannot be evaluated), which is a
// server-side condition rather than a wrong password.
func evaluate(l credentialLookup, password string, at time.Time) (decision, error) {
	if !l.found {
		return decisionUnknown, nil
	}
	if l.userStatus != "active" {
		return decisionDisabled, nil
	}
	if l.secretHash == nil || l.credentialStatus == nil {
		return decisionUnknown, nil
	}
	if *l.credentialStatus != "active" {
		return decisionDisabled, nil
	}
	if l.lockedUntil != nil && l.lockedUntil.After(at) {
		return decisionLocked, nil
	}
	ok, verifyErr := credential.VerifyPassword(password, *l.secretHash)
	if verifyErr != nil {
		return decisionUnavailable, verifyErr
	}
	if !ok {
		return decisionWrongPassword, nil
	}
	return decisionOK, nil
}

// Authenticate resolves a tenant-scoped username/password login. It performs a
// single consistent read of the user and its password credential, rejects
// disabled users and credentials, honors an unexpired lockout window before any
// password work, and verifies the password in constant time via the shared
// hashing primitive. It never writes; lockout counters are advanced only by
// Login.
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
	l, err := s.loadCredential(ctx, tx, tenantID, globalEmployeeNo, false)
	if err != nil {
		return AuthenticatedIdentity{}, err
	}
	d, err := evaluate(l, password, at)
	if err != nil {
		return AuthenticatedIdentity{}, fmt.Errorf("%w: %v", ErrCredentialUnavailable, err)
	}
	switch d {
	case decisionOK:
		if err := tx.Commit(ctx); err != nil {
			return AuthenticatedIdentity{}, err
		}
		return AuthenticatedIdentity{
			TenantID:         tenantID,
			UserID:           l.userID,
			GlobalEmployeeNo: l.employeeNo,
			DisplayName:      l.displayName,
		}, nil
	case decisionUnknown, decisionWrongPassword:
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	case decisionDisabled:
		return AuthenticatedIdentity{}, ErrAccountDisabled
	case decisionLocked:
		return AuthenticatedIdentity{}, ErrAccountLocked
	default:
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	}
}

// Login verifies a tenant-scoped username/password credential and, unlike
// Authenticate, advances the lockout state machine. It opens one transaction,
// locks the user row FOR UPDATE so concurrent attempts for the same user
// serialize, then re-reads the clock after the lock is held. On a wrong
// password it increments failed_attempts and, once the counter reaches
// MaxFailedAttempts, sets locked_until to now+LockDuration. On a correct
// password it clears failed_attempts and locked_until. A locked credential
// returns ErrAccountLocked without touching the counter or verifying the
// password. It never records to audit_events (lockout state is rate-limit
// telemetry, not a business write) and has no HTTP surface yet.
func (s Service) Login(ctx context.Context, tenantID, globalEmployeeNo, password string) (AuthenticatedIdentity, error) {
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
	l, err := s.loadCredential(ctx, tx, tenantID, globalEmployeeNo, true)
	if err != nil {
		return AuthenticatedIdentity{}, err
	}
	// lock-then-recheck: sample the clock only after the row lock is held, so
	// the lockout-window decision and the lock expiry we write are consistent.
	at := s.currentTime()
	d, err := evaluate(l, password, at)
	if err != nil {
		return AuthenticatedIdentity{}, fmt.Errorf("%w: %v", ErrCredentialUnavailable, err)
	}
	switch d {
	case decisionOK:
		if _, err := tx.Exec(ctx, `
UPDATE user_credentials
SET failed_attempts=0, locked_until=NULL, updated_at=$3
WHERE tenant_id=$1 AND user_id=$2 AND kind='password'`,
			tenantID, l.userID, at); err != nil {
			return AuthenticatedIdentity{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return AuthenticatedIdentity{}, err
		}
		return AuthenticatedIdentity{
			TenantID:         tenantID,
			UserID:           l.userID,
			GlobalEmployeeNo: l.employeeNo,
			DisplayName:      l.displayName,
		}, nil
	case decisionWrongPassword:
		lockUntil := at.Add(s.lockDuration())
		maxAttempts := s.maxFailedAttempts()
		if _, err := tx.Exec(ctx, `
UPDATE user_credentials
SET failed_attempts=failed_attempts+1,
    locked_until=CASE WHEN failed_attempts+1>=$3 THEN $4 ELSE locked_until END,
    updated_at=$5
WHERE tenant_id=$1 AND user_id=$2 AND kind='password'`,
			tenantID, l.userID, maxAttempts, lockUntil, at); err != nil {
			return AuthenticatedIdentity{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return AuthenticatedIdentity{}, err
		}
		return AuthenticatedIdentity{}, ErrInvalidCredentials
	default:
		// decisionUnknown, decisionDisabled, decisionLocked: nothing to write.
		return AuthenticatedIdentity{}, loginDecisionError(d)
	}
}

// loginDecisionError maps a non-mutating decision to its sentinel error.
func loginDecisionError(d decision) error {
	switch d {
	case decisionDisabled:
		return ErrAccountDisabled
	case decisionLocked:
		return ErrAccountLocked
	default:
		return ErrInvalidCredentials
	}
}