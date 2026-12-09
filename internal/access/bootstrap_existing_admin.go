package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// BootstrapExistingAdminRequest names an identity that already exists in the
// tenant and asks for it to become that tenant's first group administrator. It
// creates nothing: no user, no membership. Those two omissions are the whole
// point — see BootstrapExistingGroupAdmin for why a second bootstrap entry point
// is needed at all.
type BootstrapExistingAdminRequest struct {
	// TenantCode is the tenant code, the natural operator-facing identifier.
	TenantCode string
	// MembershipID is the user_organizations row to elevate. It is a
	// user_organizations id, not a user id: authority attaches to an employment,
	// so the same person may be elevated through one membership and not another.
	MembershipID string
}

// BootstrapExistingAdminResult carries the identifiers involved. Nothing is
// generated except GrantID, so the rest are the identifiers the operator supplied
// by lookup; they are returned so the run can be verified and traced.
type BootstrapExistingAdminResult struct {
	TenantID       string
	OrganizationID string
	UserID         string
	MembershipID   string
	GrantID        string
}

// BootstrapExistingGroupAdmin promotes an existing, active employment to the
// first group administrator of its tenant.
//
// BootstrapGroupAdmin is the other half of the bootstrap and they are not
// interchangeable. BootstrapGroupAdmin inserts a new user, which is right for a
// tenant with no people yet but useless once people exist: there is no path from
// "imported a directory" to "first administrator", because GrantAdminRole refuses
// any caller who is not already a group_admin. Every administrator a tenant has
// must trace back to a bootstrap run, so a tenant provisioned by import alone can
// never produce one. This operation closes that path by elevating a membership the
// tenant already has.
//
// Like BootstrapGroupAdmin it takes no TrustedIdentity — there is no administrator
// to authenticate yet, which is the gap it closes — and is therefore a privileged
// local operation gated by its caller, not by configuration in the service.
//
// The target membership must already satisfy exactly what resolve() requires of an
// acting identity: active user, active membership inside its effective window,
// active organization, active legal entity, all in the target tenant. Elevating an
// identity that resolve() would reject would create an administrator who cannot
// act, so those cases are refused rather than written. is_primary is deliberately
// not required: resolve() does not look at it, and a person with several
// employments may legitimately be an administrator through a secondary one.
//
// The grant is an unscoped group_admin, matching what BootstrapGroupAdmin and
// GrantAdminRole produce for the same role.
//
// It is a business write: the grant insert and the audit record share one
// transaction, and a failed audit fails the whole operation (invariant 1). The
// audit row records the elevated identity as its actor, because that principal is
// the one that gains authority. The reason string is bootstrap_existing, distinct
// from the plain bootstrap reason of BootstrapGroupAdmin, so the two entry points
// stay distinguishable in the audit trail.
//
// The one-shot guard is the same as BootstrapGroupAdmin's: any admin_grants row in
// the tenant, including a revoked one, means the tenant was already bootstrapped
// and this operation is refused. That guard also means the target membership
// cannot already hold a grant, so no duplicate-grant check is needed here. The
// tenant row is locked first (SELECT ... FOR UPDATE), so concurrent bootstrap runs
// serialize and the second one observes the grant the first one committed.
//
// MembershipID is not parsed in Go. As elsewhere in this package it is passed
// through as text and Postgres validates the uuid form, so a malformed value is
// rejected by the database and rolls the transaction back; no row is written.
func (s Service) BootstrapExistingGroupAdmin(ctx context.Context, req BootstrapExistingAdminRequest) (BootstrapExistingAdminResult, error) {
	var result BootstrapExistingAdminResult
	if s.DB == nil {
		return result, ErrInvalidIdentity
	}
	req.TenantCode = strings.TrimSpace(req.TenantCode)
	req.MembershipID = strings.TrimSpace(req.MembershipID)
	if req.TenantCode == "" || req.MembershipID == "" || len(req.TenantCode) > maxBootstrapTenantCode ||
		strings.ContainsRune(req.TenantCode, 0) || strings.ContainsRune(req.MembershipID, 0) {
		return result, ErrInvalidRequest
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()

	// Lock the tenant row so two concurrent bootstraps serialize; the second one
	// then sees the grant the first one committed.
	var tenantID string
	var tenantStatus string
	err = tx.QueryRow(ctx, `
SELECT id,status FROM tenants WHERE code=$1 FOR UPDATE`, req.TenantCode).
		Scan(&tenantID, &tenantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if tenantStatus != "active" {
		return result, ErrConflict
	}
	result.TenantID = tenantID

	// One-shot guard, identical to BootstrapGroupAdmin's: any grant row at all,
	// including a revoked one, means this tenant was already bootstrapped.
	var granted bool
	if err := tx.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM admin_grants WHERE tenant_id=$1)", tenantID).Scan(&granted); err != nil {
		return result, err
	}
	if granted {
		return result, ErrBootstrapAlreadyDone
	}

	// Load the target employment and its user together. Both must be active, and
	// the employment must be inside its effective window, or resolve() would refuse
	// the identity this run is about to create. is_primary is not selected on
	// purpose: resolve() never looks at it.
	var userID, membershipStatus, userStatus string
	var organizationID string
	var effectiveFrom time.Time
	var effectiveTo *time.Time
	err = tx.QueryRow(ctx, `
SELECT uo.organization_id,uo.status,uo.effective_from,uo.effective_to,uo.user_id,u.status
FROM user_organizations uo
JOIN users u ON u.id=uo.user_id
WHERE uo.tenant_id=$1 AND uo.id=$2`, tenantID, req.MembershipID).
		Scan(&organizationID, &membershipStatus, &effectiveFrom, &effectiveTo, &userID, &userStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if membershipStatus != "active" || userStatus != "active" || !currentWindow(effectiveFrom, effectiveTo, at) {
		return result, ErrConflict
	}
	result.UserID = userID
	result.MembershipID = req.MembershipID

	// The organization must be active and carry an active legal entity; the inner
	// join also excludes virtual groups, which have no legal entity.
	var orgStatus, legalStatus string
	err = tx.QueryRow(ctx, `
SELECT o.status,l.status FROM organizations o
JOIN legal_entities l ON l.tenant_id=o.tenant_id AND l.id=o.legal_entity_id
WHERE o.tenant_id=$1 AND o.id=$2`, tenantID, organizationID).
		Scan(&orgStatus, &legalStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if orgStatus != "active" || legalStatus != "active" {
		return result, ErrConflict
	}
	result.OrganizationID = organizationID

	if err := tx.QueryRow(ctx, `
INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from)
VALUES (gen_random_uuid(),$1,$2,$3,'group_admin',$4) RETURNING id`,
		tenantID, req.MembershipID, organizationID, at).Scan(&result.GrantID); err != nil {
		return result, err
	}

	elevated := TrustedIdentity{TenantID: tenantID, UserID: result.UserID, ActingMembershipID: result.MembershipID}
	if err := audit(ctx, tx, elevated, "bootstrap_admin", "admin_grant", result.GrantID, "allow", "bootstrap_existing", at); err != nil {
		return BootstrapExistingAdminResult{}, errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return BootstrapExistingAdminResult{}, err
	}
	return result, nil
}
