package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Built-in administrator roles. They map onto admin_grants.role and the
// authorization model resolved by Service.resolve: a group_admin holds global
// (tenant-wide) authority, an organization_admin is scoped to one organization
// and may not manage administrator grants.
const (
	RoleGroupAdmin        = "group_admin"
	RoleOrganizationAdmin = "organization_admin"
)

// GrantAdminRoleRequest describes an administrator grant to create. MembershipID
// selects the organization membership that receives the role; Role is one of the
// built-in roles; ScopeOrganizationID is required for organization_admin and
// must be empty for group_admin (enforced by both this check and the table's
// CHECK constraint).
type GrantAdminRoleRequest struct {
	MembershipID        string
	Role                string
	ScopeOrganizationID string
}

// GrantAdminRole creates an active administrator grant on a target membership.
// Only a group_admin may grant; an organization_admin or an ungranted identity
// is refused (ErrNotFound, hiding the capability). The grant insert and its
// audit record share one transaction (invariant 1), and authorization follows
// the same lock-then-recheck resolution as the other administrative writes.
//
// The target membership must exist, be currently active, and belong to the
// acting tenant. An organization_admin grant requires a scope organization that
// exists, is active, and belongs to the tenant. A duplicate active grant on the
// same membership and role is refused (ErrConflict); the table has no unique
// constraint for that pair, so the check lives here.
func (s Service) GrantAdminRole(ctx context.Context, id TrustedIdentity, req GrantAdminRoleRequest) (string, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return "", ErrInvalidIdentity
	}
	req.MembershipID = strings.TrimSpace(req.MembershipID)
	req.Role = strings.TrimSpace(req.Role)
	req.ScopeOrganizationID = strings.TrimSpace(req.ScopeOrganizationID)
	if req.MembershipID == "" {
		return "", ErrInvalidRequest
	}
	switch req.Role {
	case RoleGroupAdmin:
		if req.ScopeOrganizationID != "" {
			return "", ErrInvalidRequest
		}
	case RoleOrganizationAdmin:
		if req.ScopeOrganizationID == "" {
			return "", ErrInvalidRequest
		}
	default:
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
		return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return "", err
	}
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return "", err
		}
	}
	// Only a group_admin manages administrator grants.
	if !g.all {
		return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "not_group_admin", at, ErrNotFound)
	}

	var membershipOrgID, membershipStatus string
	var effectiveFrom time.Time
	var effectiveTo *time.Time
	err = tx.QueryRow(ctx, `
SELECT organization_id,status,effective_from,effective_to FROM user_organizations
WHERE tenant_id=$1 AND id=$2`, id.TenantID, req.MembershipID).Scan(&membershipOrgID, &membershipStatus, &effectiveFrom, &effectiveTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "membership_not_found", at, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if membershipStatus != "active" || !currentWindow(effectiveFrom, effectiveTo, at) {
		return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "membership_not_active", at, ErrConflict)
	}

	if req.Role == RoleOrganizationAdmin {
		var scopeOK bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2 AND status='active')`,
			id.TenantID, req.ScopeOrganizationID).Scan(&scopeOK); err != nil {
			return "", err
		}
		if !scopeOK {
			return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "scope_not_found", at, ErrNotFound)
		}
	}

	var duplicate bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM admin_grants
WHERE tenant_id=$1 AND membership_id=$2 AND role=$3 AND status='active')`,
		id.TenantID, req.MembershipID, req.Role).Scan(&duplicate); err != nil {
		return "", err
	}
	if duplicate {
		return "", deny(ctx, tx, id, "admin_grant", "admin_grant", nil, "duplicate_grant", at, ErrConflict)
	}

	var scopeArg any
	if req.ScopeOrganizationID != "" {
		scopeArg = req.ScopeOrganizationID
	}
	var grantID string
	if err := tx.QueryRow(ctx, `
INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,status,effective_from)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,'active',$6) RETURNING id`,
		id.TenantID, req.MembershipID, membershipOrgID, req.Role, scopeArg, at).Scan(&grantID); err != nil {
		return "", err
	}
	if err := audit(ctx, tx, id, "admin_grant", "admin_grant", grantID, "allow", "scope_granted", at); err != nil {
		return "", errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return grantID, nil
}

// RevokeAdminRole marks an active administrator grant revoked so it no longer
// confers authority. Only a group_admin may revoke. Revoking the tenant's last
// active group_admin grant is refused (ErrConflict) so the management surface
// cannot lock itself out; revoking an organization_admin grant has no such
// floor. The status change and its audit record share one transaction.
func (s Service) RevokeAdminRole(ctx context.Context, id TrustedIdentity, grantID string) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" || strings.TrimSpace(grantID) == "" {
		return ErrInvalidIdentity
	}
	grantID = strings.TrimSpace(grantID)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if !g.all {
		return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "not_group_admin", at, ErrNotFound)
	}

	var role, status string
	err = tx.QueryRow(ctx, `
SELECT role,status FROM admin_grants WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, id.TenantID, grantID).Scan(&role, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "grant_not_found", at, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if status != "active" {
		return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "grant_not_active", at, ErrConflict)
	}
	if role == RoleGroupAdmin {
		var activeGroupAdmins int
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM admin_grants
WHERE tenant_id=$1 AND role=$2 AND status='active'`, id.TenantID, RoleGroupAdmin).Scan(&activeGroupAdmins); err != nil {
			return err
		}
		if activeGroupAdmins <= 1 {
			return deny(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "last_group_admin", at, ErrConflict)
		}
	}
	if _, err := tx.Exec(ctx, `
UPDATE admin_grants SET status='revoked' WHERE tenant_id=$1 AND id=$2`, id.TenantID, grantID); err != nil {
		return err
	}
	if err := audit(ctx, tx, id, "admin_revoke", "admin_grant", grantID, "allow", "scope_granted", at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	return tx.Commit(ctx)
}

// currentWindow reports whether at falls within [effectiveFrom, effectiveTo):
// the same half-open interval rule the membership queries use elsewhere.
func currentWindow(from time.Time, to *time.Time, at time.Time) bool {
	if at.Before(from) {
		return false
	}
	return to == nil || at.Before(*to)
}
