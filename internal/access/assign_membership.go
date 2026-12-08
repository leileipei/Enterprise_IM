package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// maxAssignMembershipTitle caps the membership title, mirroring the bound the
// user-provisioning path already applies to the same column.
const maxAssignMembershipTitle = 100

// ErrExclusionViolation is not exported; the table's GIST EXCLUDE constraints are
// the independent backstop (invariant 3). This maps their SQLSTATE to ErrConflict
// so a raced overlapping assignment surfaces as a clean client error.
const exclusionViolationSQLState = "23P01"

// AssignMembershipRequest describes an additional organization membership to
// assign to an existing user. The new membership is non-primary and starts at the
// operation time; EffectiveTo, when set, must fall after it. Title is optional.
type AssignMembershipRequest struct {
	UserID         string
	OrganizationID string
	Title          string
	EffectiveTo    *time.Time
}

// AssignMembership creates one additional (non-primary) organization membership
// for an existing active user. It is a business write: the membership insert and
// its audit record share one transaction (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes: the acting identity must hold grants covering the target
// organization. The target organization must be active, must not be a virtual
// group (the no_virtual trigger rejects such memberships), and must be within the
// acting scope. The target user must exist in the tenant and be active.
//
// A user who already holds a currently-active membership in the target
// organization is refused (ErrConflict) before insert; the table's GIST EXCLUDE
// constraint remains the authoritative backstop for any residual race, mapped to
// ErrConflict here. The assigned membership is always non-primary: promoting or
// transferring the primary membership is a separate operation that must first end
// the existing primary (the primary EXCLUDE forbids two overlapping primaries).
func (s Service) AssignMembership(ctx context.Context, id TrustedIdentity, req AssignMembershipRequest) (string, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return "", ErrInvalidIdentity
	}
	req.UserID = strings.TrimSpace(req.UserID)
	req.OrganizationID = strings.TrimSpace(req.OrganizationID)
	req.Title = strings.TrimSpace(req.Title)
	if req.UserID == "" || req.OrganizationID == "" || len(req.Title) > maxAssignMembershipTitle {
		return "", ErrInvalidRequest
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return "", err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return "", err
		}
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(at) {
		return "", ErrInvalidRequest
	}
	if g.empty() {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "not_visible", at, ErrNotFound)
	}

	// The target organization must be active, non-virtual, and within scope.
	var orgActive bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2 AND status='active' AND org_type <> 'virtual_group')`,
		id.TenantID, req.OrganizationID).Scan(&orgActive); err != nil {
		return "", err
	}
	if !orgActive || !g.allows(req.OrganizationID) {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "org_not_visible", at, ErrNotFound)
	}

	// The target user must exist in the tenant and be active.
	var userStatus string
	err = tx.QueryRow(ctx, `
SELECT status FROM users WHERE tenant_id=$1 AND id=$2`, id.TenantID, req.UserID).Scan(&userStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "user_not_found", at, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if userStatus != "active" {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "user_not_active", at, ErrConflict)
	}

	// Refuse a second membership that overlaps a currently-active one in the same
	// organization. The GIST EXCLUDE below is the authoritative backstop.
	var overlapping bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM user_organizations
WHERE tenant_id=$1 AND user_id=$2 AND organization_id=$3 AND status='active'
  AND effective_from <= $4 AND (effective_to IS NULL OR effective_to > $4))`,
		id.TenantID, req.UserID, req.OrganizationID, at).Scan(&overlapping); err != nil {
		return "", err
	}
	if overlapping {
		return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "duplicate_membership", at, ErrConflict)
	}

	var titleArg any
	if req.Title != "" {
		titleArg = req.Title
	}
	var membershipID string
	err = tx.QueryRow(ctx, `
INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,title,effective_from,effective_to,is_primary,status)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,false,'active') RETURNING id`,
		id.TenantID, req.UserID, req.OrganizationID, titleArg, at, req.EffectiveTo).Scan(&membershipID)
	if err != nil {
		if isExclusionViolation(err) {
			return "", deny(ctx, tx, id, "membership_assign", "membership", nil, "duplicate_membership", at, ErrConflict)
		}
		return "", err
	}
	if err := audit(ctx, tx, id, "membership_assign", "membership", membershipID, "allow", "scope_granted", at); err != nil {
		return "", errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return membershipID, nil
}

// isExclusionViolation reports a PostgreSQL exclusion-constraint violation
// (SQLSTATE 23P01), raised by the GIST EXCLUDE clauses on user_organizations.
func isExclusionViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == exclusionViolationSQLState
}
