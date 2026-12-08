package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// EnableDepartment reverses DisableDepartment: it puts a retired department back
// into service so AssignDepartment may name it again. It is a business write: the
// status change and its audit record share one transaction (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes. The department row is locked first with FOR UPDATE OF d so
// concurrent status changes serialize; the owning organization is read in the same
// statement without being locked, keeping this method off the lock order used by
// the organization-touching writes.
//
// Re-enabling is refused (ErrConflict) in two situations:
//
//   - the organization is no longer active, mirroring the creation rule that an
//     inactive organization accepts no department change;
//   - the department has a parent that is not active. Creation refuses an inactive
//     parent (see CreateDepartment), so allowing re-enable would let an active
//     department sit under a retired branch and keep accepting assignments. The
//     check covers the immediate parent only; a retired ancestor is reached by
//     re-enabling the parents first, top down.
//
// Ended assignments are not resurrected: they stay 'ended' and historical. No
// assignment can have been created while the department was retired, because
// AssignDepartment only accepts an active department.
func (s Service) EnableDepartment(ctx context.Context, id TrustedIdentity, departmentID string) error {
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
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, "department_enable", "department", departmentID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "not_visible", at, ErrNotFound)
	}

	// Lock the department row and read the owning organization under that lock.
	var organizationID, departmentStatus, organizationStatus string
	err = tx.QueryRow(ctx, `
SELECT d.organization_id,d.status,o.status FROM departments d
JOIN organizations o ON o.tenant_id=d.tenant_id AND o.id=d.organization_id
WHERE d.tenant_id=$1 AND d.id=$2 FOR UPDATE OF d`, id.TenantID, departmentID).
		Scan(&organizationID, &departmentStatus, &organizationStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	// Scope is checked before any state, so the status codes never reveal whether an
	// out-of-scope department exists.
	if !g.allows(organizationID) {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "org_not_visible", at, ErrNotFound)
	}
	if departmentStatus != "disabled" {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "not_active", at, ErrConflict)
	}
	if organizationStatus != "active" {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "org_not_active", at, ErrConflict)
	}

	// A retired parent must come back first: an active department must not accept
	// assignments while sitting under an inactive branch.
	if err := s.requireActiveParent(ctx, tx, id, organizationID, departmentID, at, "department_enable"); err != nil {
		return err
	}

	res, err := tx.Exec(ctx, `
UPDATE departments SET status='active' WHERE tenant_id=$1 AND id=$2 AND status='disabled'`,
		id.TenantID, departmentID)
	if err != nil {
		return err
	}
	if res.RowsAffected() != 1 {
		return deny(ctx, tx, id, "department_enable", "department", departmentID, "not_active", at, ErrConflict)
	}
	if err := audit(ctx, tx, id, "department_enable", "department", departmentID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}

// requireActiveParent refuses when the department names a parent that is missing or
// not active. The lookup is scoped to the same organization, so a parent from
// another organization is reported the same way rather than disclosed.
func (s Service) requireActiveParent(ctx context.Context, tx pgx.Tx, id TrustedIdentity, organizationID, departmentID string, at time.Time, action string) error {
	var parentID *string
	if err := tx.QueryRow(ctx,
		"SELECT parent_id FROM departments WHERE tenant_id=$1 AND id=$2", id.TenantID, departmentID).
		Scan(&parentID); err != nil {
		return err
	}
	if parentID == nil {
		return nil
	}
	var parentStatus string
	err := tx.QueryRow(ctx, `
SELECT status FROM departments WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
		id.TenantID, organizationID, *parentID).Scan(&parentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, action, "department", departmentID, "parent_not_found", at, ErrConflict)
	}
	if err != nil {
		return err
	}
	if parentStatus != "active" {
		return deny(ctx, tx, id, action, "department", departmentID, "parent_not_active", at, ErrConflict)
	}
	return nil
}
