package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AssignDepartmentRequest describes a department assignment within an existing
// organization membership. The assignment is non-primary; its effective interval
// must fit within the parent membership's interval (enforced by the
// user_departments_interval_contained trigger, pre-checked here). EffectiveTo is
// optional and, when set, must fall after the operation time and no later than
// the membership's own effective_to.
type AssignDepartmentRequest struct {
	MembershipID string
	DepartmentID string
	EffectiveTo  *time.Time
}

// AssignDepartment attaches a department to an existing organization membership.
// It is a business write: the user_departments insert and its audit record share
// one transaction (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes: the acting identity must hold grants covering the
// membership's organization. The membership must exist, be currently active, and
// belong to the acting tenant; an out-of-scope membership is hidden (ErrNotFound).
// The department must exist, be active, and belong to the same organization as
// the membership. The assigned interval must be contained in the membership
// interval, and a second assignment of the same department that overlaps a
// currently-active one is refused (ErrConflict); the table's GIST EXCLUDE remains
// the authoritative backstop for races, mapped to ErrConflict here.
//
// The assignment is always non-primary: setting or transferring the primary
// department of a membership is a separate operation (the primary EXCLUDE forbids
// two overlapping primaries).
func (s Service) AssignDepartment(ctx context.Context, id TrustedIdentity, req AssignDepartmentRequest) (string, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return "", ErrInvalidIdentity
	}
	req.MembershipID = strings.TrimSpace(req.MembershipID)
	req.DepartmentID = strings.TrimSpace(req.DepartmentID)
	if req.MembershipID == "" || req.DepartmentID == "" {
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
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return "", err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return "", deny(ctx, tx, id, "department_assign", "department", nil, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return "", err
		}
	}
	if req.EffectiveTo != nil && !req.EffectiveTo.After(at) {
		return "", ErrInvalidRequest
	}
	if g.empty() {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "not_visible", at, ErrNotFound)
	}

	// The parent membership must exist; hide it when it is outside the scope.
	var membershipOrgID, membershipStatus string
	var membershipFrom time.Time
	var membershipTo *time.Time
	err = tx.QueryRow(ctx, `
SELECT organization_id,status,effective_from,effective_to FROM user_organizations
WHERE tenant_id=$1 AND id=$2`, id.TenantID, req.MembershipID).Scan(&membershipOrgID, &membershipStatus, &membershipFrom, &membershipTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "membership_not_found", at, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if !g.allows(membershipOrgID) {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "org_not_visible", at, ErrNotFound)
	}
	if membershipStatus != "active" || !currentWindow(membershipFrom, membershipTo, at) {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "membership_not_active", at, ErrConflict)
	}

	// The department must exist, be active, and belong to the membership's org.
	// A cross-org or inactive department is hidden rather than disclosed.
	var deptOrgID, deptStatus string
	err = tx.QueryRow(ctx, `
SELECT organization_id,status FROM departments WHERE tenant_id=$1 AND id=$2`, id.TenantID, req.DepartmentID).Scan(&deptOrgID, &deptStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "department_not_found", at, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if deptStatus != "active" || deptOrgID != membershipOrgID {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "department_not_in_org", at, ErrNotFound)
	}

	// The department interval [at, EffectiveTo) must fit the membership interval
	// [membershipFrom, membershipTo); the containment trigger is the backstop.
	// membershipFrom <= at already holds because the membership is active.
	if membershipTo != nil && (req.EffectiveTo == nil || req.EffectiveTo.After(*membershipTo)) {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "interval_not_contained", at, ErrConflict)
	}

	// Refuse a second assignment of the same department that overlaps a
	// currently-active one. The GIST EXCLUDE below is the authoritative backstop.
	var overlapping bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM user_departments
WHERE tenant_id=$1 AND user_organization_id=$2 AND department_id=$3 AND status='active'
  AND effective_from <= $4 AND (effective_to IS NULL OR effective_to > $4))`,
		id.TenantID, req.MembershipID, req.DepartmentID, at).Scan(&overlapping); err != nil {
		return "", err
	}
	if overlapping {
		return "", deny(ctx, tx, id, "department_assign", "department", nil, "duplicate_department", at, ErrConflict)
	}

	var userDepartmentID string
	err = tx.QueryRow(ctx, `
INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,effective_to,is_primary,status)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,false,'active') RETURNING id`,
		id.TenantID, req.MembershipID, membershipOrgID, req.DepartmentID, at, req.EffectiveTo).Scan(&userDepartmentID)
	if err != nil {
		if isExclusionViolation(err) {
			return "", deny(ctx, tx, id, "department_assign", "department", nil, "duplicate_department", at, ErrConflict)
		}
		return "", err
	}
	if err := audit(ctx, tx, id, "department_assign", "department", userDepartmentID, "allow", "scope_granted", at); err != nil {
		return "", errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return userDepartmentID, nil
}
