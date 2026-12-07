package access

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

// MinPasswordLength is the shortest accepted password length enforced by the
// credential storage layer. The hashing primitive (internal/credential) only
// rejects empty and over-long input; this floor is a storage-layer policy so a
// caller cannot persist a trivially short secret. It can be tightened later at
// the endpoint layer without changing the stored format.
const MinPasswordLength = 10

// ErrPasswordTooShort reports a password below MinPasswordLength.
var ErrPasswordTooShort = errors.New("password is too short")

// SetUserPassword sets (or resets) the password credential for a target user
// within the acting administrator's grant scope. The password is hashed before
// the transaction opens so PBKDF2 work does not hold row locks. Setting also
// re-enables a disabled credential and clears any lockout counters, so an
// administrator reset always yields a usable account. Authorization, resource
// state, and the write share one transaction; the audit record is written in
// the same transaction as the credential change.
func (s Service) SetUserPassword(ctx context.Context, id TrustedIdentity, targetUserID, password string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || targetUserID == "" {
		return ErrInvalidIdentity
	}
	if len(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	secretHash, err := credential.HashPassword(password)
	if err != nil {
		return err
	}
	return s.writeCredential(ctx, id, targetUserID, "credential_set", func(ctx context.Context, tx pgx.Tx, at time.Time) error {
		_, err := tx.Exec(ctx, `
INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status,failed_attempts,locked_until,password_updated_at,updated_at)
VALUES ($1,$2,'password',$3,'active',0,NULL,$4,$4)
ON CONFLICT (tenant_id,user_id,kind) DO UPDATE SET
  secret_hash=EXCLUDED.secret_hash,
  status='active',
  failed_attempts=0,
  locked_until=NULL,
  password_updated_at=EXCLUDED.password_updated_at,
  updated_at=EXCLUDED.updated_at`, id.TenantID, targetUserID, secretHash, at)
		return err
	})
}

// DisableUserCredential marks the target user's password credential disabled so
// it can no longer authenticate, without deleting the row or the user. It is a
// no-op-safe error when no credential exists. Authorization and the state change
// share one transaction with its audit record.
func (s Service) DisableUserCredential(ctx context.Context, id TrustedIdentity, targetUserID string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || targetUserID == "" {
		return ErrInvalidIdentity
	}
	return s.writeCredential(ctx, id, targetUserID, "credential_disable", func(ctx context.Context, tx pgx.Tx, at time.Time) error {
		tag, err := tx.Exec(ctx, `
UPDATE user_credentials SET status='disabled',updated_at=$3
WHERE tenant_id=$1 AND user_id=$2 AND kind='password'`, id.TenantID, targetUserID, at)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errCredentialAbsent
		}
		return nil
	})
}

// errCredentialAbsent is an internal signal that a disable targeted a user with
// no stored credential; it is translated to ErrNotFound by the shared writer.
var errCredentialAbsent = errors.New("credential absent")

// writeCredential runs the common authorization and locking sequence shared by
// credential writes, then invokes write within the same transaction. It locks
// the target user row, resolves the acting administrator's grants with a
// lock-then-recheck, confirms the target is an active user inside the grant
// scope, and audits the outcome (allow or deny) in the same transaction.
func (s Service) writeCredential(ctx context.Context, id TrustedIdentity, targetUserID, action string, write func(context.Context, pgx.Tx, time.Time) error) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, action, "user_credential", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, action, "user_credential", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, action, "user_credential", targetUserID, "not_visible", at, ErrNotFound)
	}
	// Lock the target user so concurrent credential writes serialize, then read
	// its status under that lock.
	var targetStatus string
	err = tx.QueryRow(ctx, `
SELECT status FROM users WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, id.TenantID, targetUserID).Scan(&targetStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, action, "user_credential", targetUserID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	// The target is manageable only when it holds an active membership in an
	// organization the acting administrator's grants cover.
	orgRows, err := tx.Query(ctx, `
SELECT m.organization_id FROM user_organizations m
JOIN organizations o ON o.tenant_id=m.tenant_id AND o.id=m.organization_id
WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND o.status='active'
  AND m.effective_from <= $3 AND (m.effective_to IS NULL OR $3 < m.effective_to)`,
		id.TenantID, targetUserID, at)
	if err != nil {
		return err
	}
	managed := false
	for orgRows.Next() {
		var organizationID string
		if err := orgRows.Scan(&organizationID); err != nil {
			orgRows.Close()
			return err
		}
		if g.allows(organizationID) {
			managed = true
			break
		}
	}
	err = orgRows.Err()
	orgRows.Close()
	if err != nil {
		return err
	}
	if !managed {
		return deny(ctx, tx, id, action, "user_credential", targetUserID, "not_visible", at, ErrNotFound)
	}
	if targetStatus != "active" {
		return deny(ctx, tx, id, action, "user_credential", targetUserID, "not_active", at, ErrConflict)
	}
	if err := write(ctx, tx, at); err != nil {
		if errors.Is(err, errCredentialAbsent) {
			return deny(ctx, tx, id, action, "user_credential", targetUserID, "credential_absent", at, ErrNotFound)
		}
		return err
	}
	if err := audit(ctx, tx, id, action, "user_credential", targetUserID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}