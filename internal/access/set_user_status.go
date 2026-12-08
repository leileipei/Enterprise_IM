package access

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// User lifecycle states map onto users.status (active/frozen/departed). The
// state machine below is the only set of transitions the management surface
// allows; departed is terminal.
const (
	UserStatusActive   = "active"
	UserStatusFrozen   = "frozen"
	UserStatusDeparted = "departed"
)

// userStatusTransitions lists the allowed target state for each current state.
// A transition is valid only when the requested state appears in the current
// state's set; departed is terminal and current-state-equal requests are
// rejected so a caller must be intentional about a no-op.
var userStatusTransitions = map[string][]string{
	UserStatusActive:   {UserStatusFrozen, UserStatusDeparted},
	UserStatusFrozen:   {UserStatusActive, UserStatusDeparted},
	UserStatusDeparted: nil,
}

// validUserStatus reports whether s is one of the three lifecycle states.
func validUserStatus(s string) bool {
	switch s {
	case UserStatusActive, UserStatusFrozen, UserStatusDeparted:
		return true
	}
	return false
}

// userStatusTransitionAllowed reports whether moving from current to next is a
// legal lifecycle transition.
func userStatusTransitionAllowed(current, next string) bool {
	for _, candidate := range userStatusTransitions[current] {
		if candidate == next {
			return true
		}
	}
	return false
}

// SetUserStatus moves a target user between lifecycle states (freeze, restore,
// depart) within the acting administrator's grant scope. It is a business
// write: the status change and its audit record share one transaction, and a
// failed audit fails the whole operation (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the
// other administrative writes. The target user must exist, be inside the grant
// scope, and currently be active or frozen; departed is terminal and any
// transition out of it (or a no-op onto the current state) is refused with
// ErrConflict. Freezing or departing a user immediately blocks local login,
// because the authentication layer only accepts users whose status is active.
//
// This method changes only users.status. It does not end the user's
// organization memberships; terminating memberships is a separate operation
// (see EndMembership). A departed user therefore keeps their membership rows,
// which stay inert while the status blocks authentication.
func (s Service) SetUserStatus(ctx context.Context, id TrustedIdentity, targetUserID, newStatus string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || targetUserID == "" {
		return ErrInvalidIdentity
	}
	if !validUserStatus(newStatus) {
		return ErrInvalidRequest
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, "user_update", "user", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, "user_update", "user", targetUserID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, "user_update", "user", targetUserID, "not_visible", at, ErrNotFound)
	}
	// Lock the target user so concurrent status changes serialize, then read its
	// current status under that lock.
	var currentStatus string
	err = tx.QueryRow(ctx, `
SELECT status FROM users WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, id.TenantID, targetUserID).Scan(&currentStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, "user_update", "user", targetUserID, "not_visible", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	// The target is manageable only when it holds an active membership in an
	// organization the acting administrator's grants cover.
	var organizationID string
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
		return deny(ctx, tx, id, "user_update", "user", targetUserID, "not_visible", at, ErrNotFound)
	}
	if !userStatusTransitionAllowed(currentStatus, newStatus) {
		return deny(ctx, tx, id, "user_update", "user", targetUserID, "invalid_transition", at, ErrConflict)
	}
	if _, err := tx.Exec(ctx, `
UPDATE users SET status=$3 WHERE tenant_id=$1 AND id=$2`, id.TenantID, targetUserID, newStatus); err != nil {
		return err
	}
	if err := audit(ctx, tx, id, "user_update", "user", targetUserID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}
