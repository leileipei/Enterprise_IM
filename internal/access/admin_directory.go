package access

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxManagedDirectoryRows bounds one management directory read. Directories have
// no cursor infrastructure, so a cap plus an explicit truncated flag is the
// honest answer: a caller can always tell a complete list from a partial one
// instead of silently treating a truncated page as the whole directory.
const maxManagedDirectoryRows = 200

// ManagedOrganization is one organization the acting administrator may see.
type ManagedOrganization struct {
	ID       string
	Code     string
	Name     string
	OrgType  string
	Status   string
	ParentID string
}

// ManagedDepartment is one department the acting administrator may see.
type ManagedDepartment struct {
	ID       string
	Code     string
	Name     string
	ParentID string
	Status   string
}

// AdminGrantView is one admin_grants row as an administrator reads it back.
// Revoked rows are included on purpose: an administrator reconciling who holds
// rights needs the history, not just the current state.
type AdminGrantView struct {
	ID                  string
	MembershipID        string
	MembershipOrgID     string
	Role                string
	ScopeOrganizationID string
	Status              string
	EffectiveFrom       time.Time
	EffectiveTo         *time.Time
}

// managedDirectory reads one directory projection inside a transaction, applying
// the same resolve → recheck → scope-judge order as GetManagedPerson and
// ListExternalIdentities: the acting identity is resolved once, resolved again
// after the clock advances, and only then used to judge scope (invariant 2).
// Every outcome — refusal, truncation, and success alike — is audited in the
// same transaction as the data it exposes (invariant 1).
func (s Service) managedDirectory(ctx context.Context, id TrustedIdentity, action, resourceType string,
	resourceID any, reason string, notFound error, read func(context.Context, pgx.Tx, TrustedIdentity, grants, time.Time) error) error {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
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
		return deny(ctx, tx, id, action, resourceType, resourceID, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return err
	}
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return deny(ctx, tx, id, action, resourceType, resourceID, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return err
		}
	}
	if g.empty() {
		return deny(ctx, tx, id, action, resourceType, resourceID, "not_visible", at, notFound)
	}
	if err := read(ctx, tx, id, g, at); err != nil {
		return err
	}
	if err := audit(ctx, tx, id, action, resourceType, resourceID, "allow", reason, at); err != nil {
		return errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return nil
}

// ListManagedOrganizations returns the organizations inside the acting
// administrator's grant scope. A group administrator sees every active
// organization; an organization administrator sees only the ones they scope to.
// The second result reports truncation.
func (s Service) ListManagedOrganizations(ctx context.Context, id TrustedIdentity) ([]ManagedOrganization, bool, error) {
	var organizations []ManagedOrganization
	var truncated bool
	err := s.managedDirectory(ctx, id, "directory_view", "organization", nil, "scope_granted", ErrNotFound,
		func(ctx context.Context, tx pgx.Tx, id TrustedIdentity, g grants, at time.Time) error {
			// An organization administrator is scoped by id, never by a
			// scope column on this table: admin_grants.scope_organization_id is
			// what names the scope, and resolve() has already collected it.
			query := `
SELECT id, code, name, org_type, status, COALESCE(parent_id::text,'') FROM organizations
WHERE tenant_id=$1 AND status='active' AND id = ANY($2)
ORDER BY code LIMIT $3`
			args := []any{id.TenantID, []string{}, maxManagedDirectoryRows + 1}
			if g.all {
				query = `
SELECT id, code, name, org_type, status, COALESCE(parent_id::text,'') FROM organizations
WHERE tenant_id=$1 AND status='active'
ORDER BY code LIMIT $2`
				args = []any{id.TenantID, maxManagedDirectoryRows + 1}
			} else {
				scope := make([]string, 0, len(g.organizations))
				for organizationID := range g.organizations {
					scope = append(scope, organizationID)
				}
				args[1] = scope
			}
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item ManagedOrganization
				if err := rows.Scan(&item.ID, &item.Code, &item.Name, &item.OrgType, &item.Status, &item.ParentID); err != nil {
					return err
				}
				organizations = append(organizations, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(organizations) > maxManagedDirectoryRows {
				organizations = organizations[:maxManagedDirectoryRows]
				truncated = true
			}
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	return organizations, truncated, nil
}

// ListManagedDepartments returns the departments of one organization. An
// organization outside the caller's scope is reported as not found rather than
// as an empty list, so the endpoint discloses neither that the organization
// exists nor how many departments it holds.
func (s Service) ListManagedDepartments(ctx context.Context, id TrustedIdentity, organizationID string) ([]ManagedDepartment, bool, error) {
	if organizationID == "" {
		return nil, false, ErrInvalidIdentity
	}
	var departments []ManagedDepartment
	var truncated bool
	err := s.managedDirectory(ctx, id, "directory_view", "department", organizationID, "scope_granted", ErrNotFound,
		func(ctx context.Context, tx pgx.Tx, id TrustedIdentity, g grants, at time.Time) error {
			if !g.allows(organizationID) {
				return deny(ctx, tx, id, "directory_view", "department", organizationID, "not_visible", at, ErrNotFound)
			}
			// Confirm the organization exists in this tenant before reading its
			// departments. Without this a group administrator asking about an
			// unknown id would get an empty list while a scoped administrator
			// gets a 404 for the same shape of mistake, and the rest of the
			// management surface answers an unknown target with 404 either way.
			var exists bool
			err := tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2 AND status='active')`,
				id.TenantID, organizationID).Scan(&exists)
			if err != nil {
				return err
			}
			if !exists {
				return deny(ctx, tx, id, "directory_view", "department", organizationID, "not_visible", at, ErrNotFound)
			}
			rows, err := tx.Query(ctx, `
SELECT id, code, name, COALESCE(parent_id::text,''), status FROM departments
WHERE tenant_id=$1 AND organization_id=$2 AND status='active'
ORDER BY code LIMIT $3`, id.TenantID, organizationID, maxManagedDirectoryRows+1)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item ManagedDepartment
				if err := rows.Scan(&item.ID, &item.Code, &item.Name, &item.ParentID, &item.Status); err != nil {
					return err
				}
				departments = append(departments, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(departments) > maxManagedDirectoryRows {
				departments = departments[:maxManagedDirectoryRows]
				truncated = true
			}
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	return departments, truncated, nil
}

// ListMembershipAdminGrants returns every admin_grants row for one membership,
// revoked ones included. The membership must belong to an organization inside
// the caller's scope; anything else is reported as not found so the endpoint
// cannot be used to probe which memberships exist.
func (s Service) ListMembershipAdminGrants(ctx context.Context, id TrustedIdentity, membershipID string) ([]AdminGrantView, bool, error) {
	if membershipID == "" {
		return nil, false, ErrInvalidIdentity
	}
	var grantsFound []AdminGrantView
	var truncated bool
	err := s.managedDirectory(ctx, id, "admin_grant_view", "admin_grant", membershipID, "scope_granted", ErrNotFound,
		func(ctx context.Context, tx pgx.Tx, id TrustedIdentity, g grants, at time.Time) error {
			var organizationID string
			err := tx.QueryRow(ctx, `
SELECT organization_id::text FROM user_organizations WHERE tenant_id=$1 AND id=$2`,
				id.TenantID, membershipID).Scan(&organizationID)
			if errors.Is(err, pgx.ErrNoRows) {
				return deny(ctx, tx, id, "admin_grant_view", "admin_grant", membershipID, "not_visible", at, ErrNotFound)
			}
			if err != nil {
				return err
			}
			if !g.allows(organizationID) {
				return deny(ctx, tx, id, "admin_grant_view", "admin_grant", membershipID, "not_visible", at, ErrNotFound)
			}
			rows, err := tx.Query(ctx, `
SELECT id, membership_id::text, membership_organization_id::text, role,
       COALESCE(scope_organization_id::text,''), status, effective_from, effective_to
FROM admin_grants WHERE tenant_id=$1 AND membership_id=$2
ORDER BY effective_from, id LIMIT $3`, id.TenantID, membershipID, maxManagedDirectoryRows+1)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item AdminGrantView
				if err := rows.Scan(&item.ID, &item.MembershipID, &item.MembershipOrgID, &item.Role,
					&item.ScopeOrganizationID, &item.Status, &item.EffectiveFrom, &item.EffectiveTo); err != nil {
					return err
				}
				grantsFound = append(grantsFound, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(grantsFound) > maxManagedDirectoryRows {
				grantsFound = grantsFound[:maxManagedDirectoryRows]
				truncated = true
			}
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	return grantsFound, truncated, nil
}
