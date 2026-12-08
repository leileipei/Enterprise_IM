package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

func grantRow(t *testing.T, conn *pgx.Conn, grantID string) (membershipID, membershipOrg, role string, scope *string, status string) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), `
SELECT membership_id,membership_organization_id,role,scope_organization_id,status
FROM admin_grants WHERE tenant_id=$1 AND id=$2`, tenantA, grantID).
		Scan(&membershipID, &membershipOrg, &role, &scope, &status); err != nil {
		t.Fatalf("load grant %s: %v", grantID, err)
	}
	return membershipID, membershipOrg, role, scope, status
}

func TestGrantAdminRoleCreatesActiveGrantAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	grantID, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID:        personM,
		Role:                access.RoleOrganizationAdmin,
		ScopeOrganizationID: orgA,
	})
	if err != nil {
		t.Fatal(err)
	}
	membershipID, membershipOrg, role, scope, status := grantRow(t, conn, grantID)
	if membershipID != personM || membershipOrg != orgA || role != "organization_admin" || status != "active" || scope == nil || *scope != orgA {
		t.Fatalf("unexpected grant row: %q %q %q %v %q", membershipID, membershipOrg, role, scope, status)
	}
	if got := auditCount(t, conn, "admin_grant", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestGrantGroupAdminHasNullScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	grantID, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, role, scope, _ := grantRow(t, conn, grantID)
	if role != "group_admin" || scope != nil {
		t.Fatalf("group_admin must have null scope: role=%q scope=%v", role, scope)
	}
}

func TestGrantAdminRoleRequiresGroupAdmin(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID:        personM,
		Role:                access.RoleOrganizationAdmin,
		ScopeOrganizationID: orgA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("organization_admin grant: want ErrNotFound, got %v", err)
	}
}

func TestGrantAdminRoleWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("ungranted: want ErrNotFound, got %v", err)
	}
}

func TestGrantAdminRoleRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	id := identity()
	id.ActingMembershipID = personM
	if _, err := svc.GrantAdminRole(context.Background(), id, access.GrantAdminRoleRequest{
		MembershipID: personM2,
		Role:         access.RoleGroupAdmin,
	}); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("foreign acting membership: want ErrInvalidIdentity, got %v", err)
	}
}

func TestGrantAdminRoleRejectsInvalidRequestShapes(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	cases := []access.GrantAdminRoleRequest{
		{MembershipID: personM, Role: access.RoleGroupAdmin, ScopeOrganizationID: orgA},
		{MembershipID: personM, Role: access.RoleOrganizationAdmin},
		{MembershipID: personM, Role: "superadmin"},
		{MembershipID: "", Role: access.RoleGroupAdmin},
	}
	for _, req := range cases {
		if _, err := svc.GrantAdminRole(context.Background(), identity(), req); !errors.Is(err, access.ErrInvalidRequest) {
			t.Fatalf("shape %+v: want ErrInvalidRequest, got %v", req, err)
		}
	}
}

func TestGrantAdminRoleRejectsMissingMembershipOrScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: "00000000-0000-4000-8000-000000000998",
		Role:         access.RoleGroupAdmin,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("missing membership: want ErrNotFound, got %v", err)
	}
	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID:        personM,
		Role:                access.RoleOrganizationAdmin,
		ScopeOrganizationID: "00000000-0000-4000-8000-000000000997",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("missing scope org: want ErrNotFound, got %v", err)
	}
}

func TestGrantAdminRoleRejectsDuplicateActiveGrant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	}); err != nil {
		t.Fatalf("first grant: %v", err)
	}
	if _, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("duplicate grant: want ErrConflict, got %v", err)
	}
}

func TestRevokeAdminRoleRevokesAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	second, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeAdminRole(context.Background(), identity(), second); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	_, _, _, _, status := grantRow(t, conn, second)
	if status != "revoked" {
		t.Fatalf("after revoke status=%s want revoked", status)
	}
	if got := auditCount(t, conn, "admin_revoke", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestRevokeAdminRoleRefusesLastGroupAdmin(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.RevokeAdminRole(context.Background(), identity(), credGrantGroup); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("revoke last group_admin: want ErrConflict, got %v", err)
	}
	_, _, _, _, status := grantRow(t, conn, credGrantGroup)
	if status != "active" {
		t.Fatalf("last group_admin was revoked: status=%s", status)
	}
}

func TestRevokeAdminRoleOrganizationAdminHasNoFloor(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	grantID, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID:        personM,
		Role:                access.RoleOrganizationAdmin,
		ScopeOrganizationID: orgA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeAdminRole(context.Background(), identity(), grantID); err != nil {
		t.Fatalf("revoke only organization_admin: %v", err)
	}
}

func TestRevokeAdminRoleMissingOrInactive(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.RevokeAdminRole(context.Background(), identity(), "00000000-0000-4000-8000-000000000996"); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("missing grant: want ErrNotFound, got %v", err)
	}
	second, err := svc.GrantAdminRole(context.Background(), identity(), access.GrantAdminRoleRequest{
		MembershipID: personM,
		Role:         access.RoleGroupAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeAdminRole(context.Background(), identity(), second); err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeAdminRole(context.Background(), identity(), second); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("revoke already-revoked: want ErrConflict, got %v", err)
	}
}

func TestRevokeAdminRoleRequiresGroupAdmin(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if err := svc.RevokeAdminRole(context.Background(), identity(), credGrantOrgA); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("organization_admin revoke: want ErrNotFound, got %v", err)
	}
}
