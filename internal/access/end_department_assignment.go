package access

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EndDepartmentAssignment closes exactly one department assignment. It keeps the
// parent organization membership and every other assignment untouched: closing a
// department never implies leaving the organization.
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes. The acting identity must hold grants covering the
// assignment's organization; an out-of-scope or unknown assignment is hidden
// (ErrNotFound) rather than disclosed. The assignment must be currently active.
//
// Closing sets effective_to to the operation time and status to 'ended'. The
// update is guarded by the same active-and-open window predicate the pre-checks
// use, so a concurrent EndMembership (which locks and ends the parent's
// assignments first) or a duplicate end surfaces as ErrConflict instead of
// silently matching zero rows.
//
// An assignment that has not started yet, and one that starts at the operation
// time, are both ErrConflict: the table's CHECK requires a non-empty interval,
// so closing at effective_from cannot be expressed without inventing a
// timestamp. The same instant rule EndMembership applies to memberships holds.
func (s Service) EndDepartmentAssignment(ctx context.Context, id TrustedIdentity, assignmentID string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || assignmentID == "" {
		return ErrInvalidIdentity
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Lock the target row before taking the operation time, so a concurrent
	// parent-membership end (which locks the assignments after the membership)
	// cannot interleave between the re-check and the update.
	locked, err := tx.Query(ctx, `
SELECT id FROM user_departments
WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, id.TenantID, assignmentID)
	if err != nil {
		return err
	}
	for locked.Next() {
	}
	err = locked.Err()
	locked.Close()
	if err != nil {
		return err
	}
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, "department_end", "department", assignmentID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	// resolve can wait for a concurrent grant update. Recheck validity using the
	// time after its locks have been acquired.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, "department_end", "department", assignmentID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	var organizationID, status string
	var from time.Time
	var to *time.Time
	err = tx.QueryRow(ctx, `
SELECT organization_id,status,effective_from,effective_to FROM user_departments
WHERE tenant_id=$1 AND id=$2`, id.TenantID, assignmentID).Scan(&organizationID, &status, &from, &to)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, "department_end", "department", assignmentID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if !g.allows(organizationID) {
		return deny(ctx, tx, id, "department_end", "department", assignmentID, "not_visible", at, ErrNotFound)
	}
	// Closing at `at` must stay a non-empty interval (the table's CHECK requires
	// effective_to > effective_from) and the assignment must still be open.
	if status != "active" || !currentWindow(from, to, at) || !at.After(from) {
		return deny(ctx, tx, id, "department_end", "department", assignmentID, "not_active", at, ErrConflict)
	}
	result, err := tx.Exec(ctx, `
UPDATE user_departments SET effective_to=$3,status='ended'
WHERE tenant_id=$1 AND id=$2 AND status='active'
  AND effective_from < $3 AND (effective_to IS NULL OR effective_to > $3)`,
		id.TenantID, assignmentID, at)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return deny(ctx, tx, id, "department_end", "department", assignmentID, "not_active", at, ErrConflict)
	}
	if err := audit(ctx, tx, id, "department_end", "department", assignmentID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}
