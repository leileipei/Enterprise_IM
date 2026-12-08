package access

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// An external identity maps one (issuer, subject) pair — an account at an
// identity provider — onto one user in one tenant. internal/oidcauth resolves a
// token by looking that pair up, so a binding is what makes a user's login
// usable; managing them is the last piece of the user lifecycle that had no
// administrative surface (every other write path in this package already did).
//
// Two table constraints shape the whole design and are never relaxed here
// (invariant 3): the primary key is (issuer, subject) alone, so one provider
// account can belong to at most one user anywhere in the deployment, and a
// second unique index on (tenant_id, user_id, issuer) lets a user hold at most
// one account per provider. Both are checked before the insert so the common
// cases surface as a conflict rather than a driver error.

// External identity issuer and subject ceilings. The table only requires both to
// be non-blank, so the application owns the bound: an issuer is a provider URL
// and a subject an opaque provider identifier. Runes, not bytes, because both
// are compared and stored as text.
const (
	MaxIdentityIssuerRunes  = 512
	MaxIdentitySubjectRunes = 255
)

// ErrIdentitySubjectTaken reports that the (issuer, subject) pair is already
// bound to a different user. It is reported the same way whether that user sits
// in the acting tenant or another one, so the response never says which.
var ErrIdentitySubjectTaken = errors.New("external identity subject already bound")

// ExternalIdentity is one binding as an administrator may see it.
type ExternalIdentity struct {
	Issuer    string
	Subject   string
	Status    string
	CreatedAt time.Time
}

// BindExternalIdentityRequest names the user and the provider account to bind.
// UserID is taken from the request path at the endpoint layer; issuer and
// subject come from the body.
type BindExternalIdentityRequest struct {
	UserID  string
	Issuer  string
	Subject string
}

// BindExternalIdentity binds a provider account to a user so the user can sign
// in through that provider. Only issuers the deployment actually trusts may be
// bound: Service.IdentityIssuers is the allowlist and an empty list refuses
// every bind, so the capability stays closed until an operator names its
// providers (invariant 4). Binding does not create the user, enable the user,
// or touch any credential; it only records the mapping.
//
// Authority follows the same rules as a password reset: any administrator whose
// grants cover an active membership of the target user in an active
// organization may bind, because the operation is exactly as powerful as
// SetUserPassword. The target must exist, be in scope, and be active.
func (s Service) BindExternalIdentity(ctx context.Context, id TrustedIdentity, req BindExternalIdentityRequest) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return ErrInvalidIdentity
	}
	userID := strings.TrimSpace(req.UserID)
	issuer := strings.TrimSpace(req.Issuer)
	subject, subjectOK := normalizeIdentitySubject(req.Subject)
	// Shape is rejected before the transaction opens, the way a too-short password
	// is. The allowlist is not: an untrusted issuer is a meaningful refusal, so it
	// is decided inside the transaction and audited like every other one.
	if userID == "" || !subjectOK || issuer == "" ||
		utf8.RuneCountInString(issuer) > MaxIdentityIssuerRunes || hasIdentityControl(issuer) {
		return ErrInvalidRequest
	}
	return s.writeExternalIdentity(ctx, id, userID, "identity_bind", func(ctx context.Context, tx pgx.Tx, at time.Time) error {
		if !identityIssuerAllowed(issuer, s.IdentityIssuers) {
			return denyRecorded(ctx, tx, id, "identity_bind", "external_identity", userID, "issuer_not_allowed", at, ErrInvalidRequest)
		}
		return s.insertExternalIdentity(ctx, tx, id.TenantID, userID, issuer, subject)
	})
}

// DisableExternalIdentity marks one binding disabled so it stops resolving at
// authentication time, without deleting the row. The binding must exist in the
// acting tenant and be active; anything else is refused so a caller cannot
// infer state it is not allowed to see.
func (s Service) DisableExternalIdentity(ctx context.Context, id TrustedIdentity, userID, issuer, subject string) error {
	return s.setExternalIdentityStatus(ctx, id, userID, issuer, subject, "disabled", "identity_disable")
}

// EnableExternalIdentity reverses DisableExternalIdentity. It requires the
// binding to exist in the acting tenant and to be disabled.
func (s Service) EnableExternalIdentity(ctx context.Context, id TrustedIdentity, userID, issuer, subject string) error {
	return s.setExternalIdentityStatus(ctx, id, userID, issuer, subject, "active", "identity_enable")
}

// ListExternalIdentities returns every binding of a user in the acting tenant,
// disabled ones included, because an administrator who cannot see a disabled
// binding cannot re-enable it. The target user need not be active: reading a
// frozen user's bindings is how an operator works out why login fails. Scope is
// enforced the same way as every other administrative read.
func (s Service) ListExternalIdentities(ctx context.Context, id TrustedIdentity, userID string) ([]ExternalIdentity, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || strings.TrimSpace(userID) == "" {
		return nil, ErrInvalidIdentity
	}
	userID = strings.TrimSpace(userID)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return nil, deny(ctx, tx, id, "identity_list", "external_identity", userID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return nil, err
	}
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return nil, deny(ctx, tx, id, "identity_list", "external_identity", userID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return nil, err
		}
	}
	if g.empty() {
		return nil, deny(ctx, tx, id, "identity_list", "external_identity", userID, "not_visible", at, ErrNotFound)
	}
	managed, err := s.visibleTarget(ctx, tx, g, id.TenantID, userID, at)
	if err != nil {
		return nil, err
	}
	if !managed {
		return nil, deny(ctx, tx, id, "identity_list", "external_identity", userID, "not_visible", at, ErrNotFound)
	}
	rows, err := tx.Query(ctx, `
SELECT issuer,subject,status,created_at FROM external_identities
WHERE tenant_id=$1 AND user_id=$2 ORDER BY issuer,subject`, id.TenantID, userID)
	if err != nil {
		return nil, err
	}
	identities := make([]ExternalIdentity, 0)
	for rows.Next() {
		var item ExternalIdentity
		if err := rows.Scan(&item.Issuer, &item.Subject, &item.Status, &item.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		identities = append(identities, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := audit(ctx, tx, id, "identity_list", "external_identity", userID, "allow", "scope_granted", at); err != nil {
		return nil, errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return identities, nil
}

func (s Service) setExternalIdentityStatus(ctx context.Context, id TrustedIdentity, userID, issuer, subject, status, action string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return ErrInvalidIdentity
	}
	userID = strings.TrimSpace(userID)
	// Disabling and enabling are not new trust decisions: the pair must already
	// exist in the tenant, so the issuer allowlist is not consulted again. An
	// operator who later stops trusting a provider can still take bindings down.
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if userID == "" || issuer == "" || subject == "" ||
		utf8.RuneCountInString(issuer) > MaxIdentityIssuerRunes ||
		utf8.RuneCountInString(subject) > MaxIdentitySubjectRunes ||
		hasIdentityControl(issuer) || hasIdentityControl(subject) {
		return ErrInvalidRequest
	}
	return s.writeExternalIdentity(ctx, id, userID, action, func(ctx context.Context, tx pgx.Tx, at time.Time) error {
		var current string
		err := tx.QueryRow(ctx, `
SELECT status FROM external_identities
WHERE tenant_id=$1 AND user_id=$2 AND issuer=$3 AND subject=$4 FOR UPDATE`,
			id.TenantID, userID, issuer, subject).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return denyRecorded(ctx, tx, id, action, "external_identity", userID, "binding_absent", at, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if current == status {
			return denyRecorded(ctx, tx, id, action, "external_identity", userID, "binding_not_"+status, at, ErrConflict)
		}
		if _, err := tx.Exec(ctx, `
UPDATE external_identities SET status=$5
WHERE tenant_id=$1 AND user_id=$2 AND issuer=$3 AND subject=$4`,
			id.TenantID, userID, issuer, subject, status); err != nil {
			return err
		}
		return nil
	})
}

// insertExternalIdentity enforces the two table constraints as conflicts and
// still maps a losing race on either unique index back to the same errors, so
// the caller sees one vocabulary whether or not it won.
func (s Service) insertExternalIdentity(ctx context.Context, tx pgx.Tx, tenantID, userID, issuer, subject string) error {
	var takenBy string
	err := tx.QueryRow(ctx, `
SELECT user_id::text FROM external_identities WHERE issuer=$1 AND subject=$2`, issuer, subject).Scan(&takenBy)
	if err == nil {
		if takenBy == userID {
			return errIdentityBindingExists
		}
		return ErrIdentitySubjectTaken
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var bound string
	err = tx.QueryRow(ctx, `
SELECT status FROM external_identities WHERE tenant_id=$1 AND user_id=$2 AND issuer=$3`,
		tenantID, userID, issuer).Scan(&bound)
	if err == nil {
		if bound == "active" {
			return errIdentityIssuerBound
		}
		return errIdentityBindingDisabled
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO external_identities (issuer,subject,tenant_id,user_id,status)
VALUES ($1,$2,$3,$4,'active')`, issuer, subject, tenantID, userID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.ConstraintName {
			case "external_identities_pkey":
				return ErrIdentitySubjectTaken
			case "external_identities_tenant_id_user_id_issuer_key":
				return errIdentityIssuerBound
			}
		}
		return err
	}
	return nil
}

var (
	errIdentityBindingExists   = errors.New("external identity binding already exists")
	errIdentityBindingDisabled = errors.New("external identity binding is disabled")
	errIdentityIssuerBound     = errors.New("user already holds an account at this issuer")
)

// errDenied marks a refusal whose audit row was already written and committed by
// a nested deny, so the enclosing writer must neither audit nor commit again.
var errDenied = errors.New("administrative refusal already recorded")

// denyRecorded records a refusal from inside a write callback and tags it, so
// writeExternalIdentity can tell a refusal that is already on disk from a driver
// failure that must still roll the transaction back.
func denyRecorded(ctx context.Context, tx pgx.Tx, id TrustedIdentity, action, resourceType string, resourceID any, reason string, at time.Time, result error) error {
	return errors.Join(deny(ctx, tx, id, action, resourceType, resourceID, reason, at, result), errDenied)
}

// writeExternalIdentity is the authorization and locking sequence shared by the
// identity writes. It mirrors writeCredential step for step — resolve the acting
// grants, recheck after any wait, confirm the target is an active user inside
// the grant scope, then write and audit in one transaction (invariants 1 and 2)
// — with an external_identity resource type in place of user_credential. The
// two are deliberately not folded into one helper: credential.go is verified by
// its own gates, and re-plumbing it inside this increment would put unrelated
// regression risk into a change that adds a feature.
func (s Service) writeExternalIdentity(ctx context.Context, id TrustedIdentity, targetUserID, action string, write func(context.Context, pgx.Tx, time.Time) error) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, action, "external_identity", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, action, "external_identity", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, action, "external_identity", targetUserID, "not_visible", at, ErrNotFound)
	}
	var targetStatus string
	err = tx.QueryRow(ctx, `
SELECT status FROM users WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, id.TenantID, targetUserID).Scan(&targetStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, action, "external_identity", targetUserID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	managed, err := s.visibleTarget(ctx, tx, g, id.TenantID, targetUserID, at)
	if err != nil {
		return err
	}
	if !managed {
		return deny(ctx, tx, id, action, "external_identity", targetUserID, "not_visible", at, ErrNotFound)
	}
	if targetStatus != "active" {
		return deny(ctx, tx, id, action, "external_identity", targetUserID, "not_active", at, ErrConflict)
	}
	if err := write(ctx, tx, at); err != nil {
		// Checked first: a refusal the callback recorded has already been committed,
		// and its result error still matches the sentinels below, so auditing again
		// here would write a second row against a closed transaction.
		if errors.Is(err, errDenied) {
			return err
		}
		switch {
		case errors.Is(err, errIdentityBindingExists):
			return deny(ctx, tx, id, action, "external_identity", targetUserID, "binding_exists", at, ErrConflict)
		case errors.Is(err, errIdentityBindingDisabled):
			return deny(ctx, tx, id, action, "external_identity", targetUserID, "binding_disabled", at, ErrConflict)
		case errors.Is(err, errIdentityIssuerBound):
			return deny(ctx, tx, id, action, "external_identity", targetUserID, "user_issuer_bound", at, ErrConflict)
		case errors.Is(err, ErrIdentitySubjectTaken):
			return deny(ctx, tx, id, action, "external_identity", targetUserID, "subject_taken", at, ErrIdentitySubjectTaken)
		}
		return err
	}
	if err := audit(ctx, tx, id, action, "external_identity", targetUserID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}

// visibleTarget reports whether the target user exists in the tenant and holds
// an active membership in an organization the grants cover. The window is
// evaluated at at, the same instant the grants were resolved, so a recheck that
// advanced the clock cannot let a membership that ended in between decide the
// answer. Existence is never disclosed separately: an out-of-scope target and a
// missing one are the same answer (invariant 5).
func (s Service) visibleTarget(ctx context.Context, tx pgx.Tx, g grants, tenantID, targetUserID string, at time.Time) (bool, error) {
	rows, err := tx.Query(ctx, `
SELECT m.organization_id FROM user_organizations m
JOIN organizations o ON o.tenant_id=m.tenant_id AND o.id=m.organization_id
WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND o.status='active'
  AND m.effective_from <= $3 AND (m.effective_to IS NULL OR $3 < m.effective_to)`,
		tenantID, targetUserID, at)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var organizationID string
		if err := rows.Scan(&organizationID); err != nil {
			rows.Close()
			return false, err
		}
		if g.allows(organizationID) {
			rows.Close()
			return true, nil
		}
	}
	err = rows.Err()
	rows.Close()
	return false, err
}

// identityIssuerAllowed reports whether issuer is one of the deployment's
// trusted issuers. An empty allowlist allows nothing, which is what keeps the
// capability closed on a deployment that never named a provider.
func identityIssuerAllowed(issuer string, allowlist []string) bool {
	for _, allowed := range allowlist {
		if strings.TrimSpace(allowed) == issuer {
			return true
		}
	}
	return false
}

func normalizeIdentitySubject(raw string) (string, bool) {
	subject := strings.TrimSpace(raw)
	if subject == "" || utf8.RuneCountInString(subject) > MaxIdentitySubjectRunes || hasIdentityControl(subject) {
		return "", false
	}
	return subject, true
}

// hasIdentityControl reports whether s carries a NUL or any other control
// character. Both columns feed exact-match lookups at authentication time, so a
// subject that merely looks like another one must not be reachable through an
// invisible character.
func hasIdentityControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
