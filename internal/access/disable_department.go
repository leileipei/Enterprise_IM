package access

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// DisableDepartment retires a department so no further assignment can name it
// (AssignDepartment only accepts an active department). It is a business write:
// the status change and its audit record share one transaction (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes. The department row is locked first so concurrent status
// changes serialize, then the organization is re-read under that lock and the
// acting scope is re-applied; a department outside the scope is hidden
// (ErrNotFound) rather than disclosed.
//
// Disabling is refused (ErrConflict) while the department still holds an open
// assignment: any user_departments row that is not 'ended' and whose interval has
// not yet closed, including one scheduled to start in the future. Cascading those
// rows would rewrite user_departments inside a department operation, mixing two
// semantics into one call; the administrator must end the assignments first
// (EndDepartmentAssignment) and only then retire the department. Only 'ended'
// rows are historically closed and therefore do not block.
//
// This method changes only departments.status. It does not re-open or re-enable a
// department, does not reparent children, and does not touch organizations or
// memberships.
func (s Service) DisableDepartment(ctx context.Context, id TrustedIdentity, departmentID string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return ErrInvalidIdentity
	}
	departmentID = strings.TrimSpace(departmentID)
	if departmentID == "" {
		return ErrInvalidIdentity
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, "department_disable", "department", departmentID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "not_visible", at, ErrNotFound)
	}

	// Lock the department row so concurrent status changes serialize, and read the
	// owning organization under that same lock. FOR UPDATE OF d keeps the lock off
	// organizations, which no other administrative write locks in this order.
	var organizationID, departmentStatus, organizationStatus string
	err = tx.QueryRow(ctx, `
SELECT d.organization_id,d.status,o.status FROM departments d
JOIN organizations o ON o.tenant_id=d.tenant_id AND o.id=d.organization_id
WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE OF d`, id.TenantID, departmentID).
		Scan(&organizationID, &departmentStatus, &organizationStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	// Scope is checked before any state, so the status codes never reveal whether an
	// out-of-scope department exists.
	if !g.allows(organizationID) {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "org_not_visible", at, ErrNotFound)
	}
	if departmentStatus != "active" {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "not_active", at, ErrConflict)
	}
	if organizationStatus != "active" {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "org_not_active", at, ErrConflict)
	}

	// An open assignment would keep pointing at a retired department, and a future
	// one would be stranded by it. Both must be ended first.
	var openAssignments bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM user_departments
WHERE tenant_id=$1 AND department_id=$2 AND status <> 'ended'
  AND (effective_to IS NULL OR effective_to > $3))`,
		id.TenantID, departmentID, at).Scan(&openAssignments); err != nil {
		return err
	}
	if openAssignments {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "open_assignments", at, ErrConflict)
	}

	res, err := tx.Exec(ctx, `
UPDATE departments SET status='disabled' WHERE tenant_id=$1 AND id=$2 AND status='active'`,
		id.TenantID, departmentID)
	if err != nil {
		return err
	}
	if res.RowsAffected() != 1 {
		return deny(ctx, tx, id, "department_disable", "department", departmentID, "not_active", at, ErrConflict)
	}
	if err := audit(ctx, tx, id, "department_disable", "department", departmentID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}
