package access_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	directoryGrantActive   = "00000000-0000-4000-8000-000000000280"
	directoryGrantRevoked  = "00000000-0000-4000-8000-000000000281"
	directoryScopedGrant   = "00000000-0000-4000-8000-000000000282"
	directoryUnknownOrg    = "00000000-0000-4000-8000-000000000283"
	directoryUnknownMember = "00000000-0000-4000-8000-000000000284"
)

func directoryService(conn *pgx.Conn) access.Service {
	return access.Service{DB: conn, Now: func() time.Time { return fixedTime }}
}

func directoryAuditCount(t *testing.T, conn *pgx.Conn, action, resourceType, outcome string) int {
	t.Helper()
	var count int
	err := conn.QueryRow(context.Background(), `
SELECT count(*) FROM audit_events
WHERE tenant_id=$1 AND action=$2 AND resource_type=$3 AND outcome=$4`,
		tenantA, action, resourceType, outcome).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func seedGroupAdminGrant(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from)
VALUES ($1,$2,$3,$4,'group_admin','2020-01-01')`, directoryGrantActive, tenantA, adminM, orgA)
}

func seedScopedAdminGrant(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,effective_from)
VALUES ($1,$2,$3,$4,'organization_admin',$5,'2020-01-01')`, directoryScopedGrant, tenantA, adminM, orgA, orgA)
}

func TestManagedDirectoryGroupAdminSeesOwnTenantOrganizations(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	svc := directoryService(conn)

	organizations, truncated, err := svc.ListManagedOrganizations(context.Background(), identity())
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("truncated reported for two organizations")
	}
	if len(organizations) != 2 {
		t.Fatalf("unexpected organization count: %d", len(organizations))
	}
	if organizations[0].ID != orgA || organizations[0].Code != "a" || organizations[0].OrgType != "company" ||
		organizations[0].Status != "active" || organizations[0].ParentID != "" {
		t.Fatalf("unexpected first organization: %+v", organizations[0])
	}
	if organizations[1].ID != orgA2 {
		t.Fatalf("organizations not ordered by code: %+v", organizations)
	}
	for _, organization := range organizations {
		if organization.ID == orgB {
			t.Fatal("cross-tenant organization leaked")
		}
	}
	if count := directoryAuditCount(t, conn, "directory_view", "organization", "allow"); count != 1 {
		t.Fatalf("allow audit count=%d", count)
	}
}

func TestManagedDirectoryScopesOrganizationAdmin(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedScopedAdminGrant(t, conn)
	svc := directoryService(conn)

	organizations, truncated, err := svc.ListManagedOrganizations(context.Background(), identity())
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(organizations) != 1 || organizations[0].ID != orgA {
		t.Fatalf("scope leaked: truncated=%v organizations=%+v", truncated, organizations)
	}
}

func TestManagedDirectoryWithoutGrantsDeniesEveryProjection(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := directoryService(conn)
	ctx := context.Background()

	if organizations, truncated, err := svc.ListManagedOrganizations(ctx, identity()); !errors.Is(err, access.ErrNotFound) || organizations != nil || truncated {
		t.Fatalf("organizations leaked: %+v truncated=%v err=%v", organizations, truncated, err)
	}
	if departments, truncated, err := svc.ListManagedDepartments(ctx, identity(), orgA); !errors.Is(err, access.ErrNotFound) || departments != nil || truncated {
		t.Fatalf("departments leaked: %+v truncated=%v err=%v", departments, truncated, err)
	}
	if grants, truncated, err := svc.ListMembershipAdminGrants(ctx, identity(), adminM); !errors.Is(err, access.ErrNotFound) || grants != nil || truncated {
		t.Fatalf("grants leaked: %+v truncated=%v err=%v", grants, truncated, err)
	}
	for _, projection := range []struct{ action, resourceType string }{
		{"directory_view", "organization"},
		{"directory_view", "department"},
		{"admin_grant_view", "admin_grant"},
	} {
		if count := directoryAuditCount(t, conn, projection.action, projection.resourceType, "deny"); count != 1 {
			t.Fatalf("%s/%s deny audit count=%d", projection.action, projection.resourceType, count)
		}
	}
}

func TestManagedDirectoryRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	svc := directoryService(conn)
	id := identity()
	id.ActingMembershipID = ""

	if _, _, err := svc.ListManagedOrganizations(context.Background(), id); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("organizations: err=%v", err)
	}
	if _, _, err := svc.ListManagedDepartments(context.Background(), id, orgA); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("departments: err=%v", err)
	}
	if _, _, err := svc.ListMembershipAdminGrants(context.Background(), id, adminM); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("grants: err=%v", err)
	}
	if _, _, err := svc.ListManagedDepartments(context.Background(), identity(), ""); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("empty organization id: err=%v", err)
	}
	if _, _, err := svc.ListMembershipAdminGrants(context.Background(), identity(), ""); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("empty membership id: err=%v", err)
	}
}

func TestManagedDepartmentsRespectsScopeAndUnknownTargets(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	svc := directoryService(conn)
	ctx := context.Background()

	departments, truncated, err := svc.ListManagedDepartments(ctx, identity(), orgA)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(departments) != 1 || departments[0].ID != depA || departments[0].Code != "d" ||
		departments[0].Name != "部门 A" || departments[0].Status != "active" || departments[0].ParentID != "" {
		t.Fatalf("unexpected departments: truncated=%v %+v", truncated, departments)
	}

	empty, truncated, err := svc.ListManagedDepartments(ctx, identity(), orgA2)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(empty) != 0 {
		t.Fatalf("active organization without departments: truncated=%v %+v", truncated, empty)
	}

	for _, target := range []string{orgB, directoryUnknownOrg} {
		departments, truncated, err := svc.ListManagedDepartments(ctx, identity(), target)
		if !errors.Is(err, access.ErrNotFound) || departments != nil || truncated {
			t.Fatalf("target %s leaked: departments=%+v truncated=%v err=%v", target, departments, truncated, err)
		}
	}
	if count := directoryAuditCount(t, conn, "directory_view", "department", "deny"); count != 2 {
		t.Fatalf("deny audit count=%d", count)
	}
	if count := directoryAuditCount(t, conn, "directory_view", "department", "allow"); count != 2 {
		t.Fatalf("allow audit count=%d", count)
	}
}

func TestManagedDepartmentsForScopedAdminOutsideOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedScopedAdminGrant(t, conn)
	svc := directoryService(conn)

	if _, _, err := svc.ListManagedDepartments(context.Background(), identity(), orgA2); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
	if count := directoryAuditCount(t, conn, "directory_view", "department", "deny"); count != 1 {
		t.Fatalf("deny audit count=%d", count)
	}
	if count := directoryAuditCount(t, conn, "directory_view", "department", "allow"); count != 0 {
		t.Fatalf("allow audit count=%d", count)
	}
}

func TestManagedDirectoryListsMembershipGrantsIncludingRevoked(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,status,effective_from,effective_to)
VALUES ($1,$2,$3,$4,'organization_admin',$5,'revoked',$6,$7)`,
		directoryGrantRevoked, tenantA, adminM, orgA, orgA, "2021-01-01", fixedTime.Add(-time.Hour))
	svc := directoryService(conn)

	grants, truncated, err := svc.ListMembershipAdminGrants(context.Background(), identity(), adminM)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(grants) != 2 {
		t.Fatalf("revoked grant hidden: truncated=%v grants=%+v", truncated, grants)
	}
	// Ordered by effective_from, so the 2020 group grant precedes the 2021 one.
	if grants[0].ID != directoryGrantActive || grants[0].Status != "active" ||
		grants[0].Role != "group_admin" || grants[0].ScopeOrganizationID != "" ||
		grants[0].MembershipID != adminM || grants[0].MembershipOrgID != orgA ||
		grants[0].EffectiveTo != nil {
		t.Fatalf("unexpected active grant: %+v", grants[0])
	}
	if grants[1].ID != directoryGrantRevoked || grants[1].Status != "revoked" ||
		grants[1].Role != "organization_admin" || grants[1].ScopeOrganizationID != orgA {
		t.Fatalf("unexpected revoked grant: %+v", grants[1])
	}
	if grants[1].EffectiveTo == nil || !grants[1].EffectiveTo.Equal(fixedTime.Add(-time.Hour)) {
		t.Fatalf("effective_to lost: %+v", grants[1].EffectiveTo)
	}

	none, truncated, err := svc.ListMembershipAdminGrants(context.Background(), identity(), personM)
	if err != nil {
		t.Fatal(err)
	}
	if truncated || len(none) != 0 {
		t.Fatalf("membership without grants: truncated=%v %+v", truncated, none)
	}
	if count := directoryAuditCount(t, conn, "admin_grant_view", "admin_grant", "allow"); count != 2 {
		t.Fatalf("allow audit count=%d", count)
	}
}

func TestManagedDirectoryRefusesOutOfScopeMembershipGrants(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	svc := directoryService(conn)
	ctx := context.Background()

	for _, target := range []string{personBM, directoryUnknownMember} {
		grants, truncated, err := svc.ListMembershipAdminGrants(ctx, identity(), target)
		if !errors.Is(err, access.ErrNotFound) || grants != nil || truncated {
			t.Fatalf("target %s leaked: grants=%+v truncated=%v err=%v", target, grants, truncated, err)
		}
	}
	if count := directoryAuditCount(t, conn, "admin_grant_view", "admin_grant", "deny"); count != 2 {
		t.Fatalf("deny audit count=%d", count)
	}
}

func TestManagedDirectoryGrantsScopedToOtherMembership(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedScopedAdminGrant(t, conn)
	svc := directoryService(conn)

	grants, _, err := svc.ListMembershipAdminGrants(context.Background(), identity(), adminM)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].ID != directoryScopedGrant {
		t.Fatalf("unexpected grants: %+v", grants)
	}
	// adminM is the orgA membership; personM2 is the same person's orgA2
	// membership and sits outside the scope, so it must answer not found.
	if _, _, err := svc.ListMembershipAdminGrants(context.Background(), identity(), personM2); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestManagedDirectoryTruncatesEachProjection(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedGroupAdminGrant(t, conn)
	svc := directoryService(conn)
	ctx := context.Background()

	const rows = 205
	var organizationValues, departmentValues, grantValues []string
	var organizationArgs, departmentArgs, grantArgs []any
	for index := 1; index <= rows; index++ {
		organizationID := fmt.Sprintf("00000000-0000-4000-8000-%012d", 300+index)
		departmentID := fmt.Sprintf("00000000-0000-4000-8000-%012d", 600+index)
		grantID := fmt.Sprintf("00000000-0000-4000-8000-%012d", 900+index)

		base := len(organizationArgs)
		organizationValues = append(organizationValues, fmt.Sprintf("($%d,$%d,$%d,'company',$%d,$%d)",
			base+1, base+2, base+3, base+4, base+5))
		organizationArgs = append(organizationArgs, organizationID, tenantA, legalA,
			fmt.Sprintf("cap-org-%03d", index), "cap organization")

		base = len(departmentArgs)
		departmentValues = append(departmentValues, fmt.Sprintf("($%d,$%d,$%d,$%d,$%d)",
			base+1, base+2, base+3, base+4, base+5))
		departmentArgs = append(departmentArgs, departmentID, tenantA, orgA,
			fmt.Sprintf("cap-dep-%03d", index), "cap department")

		base = len(grantArgs)
		grantValues = append(grantValues, fmt.Sprintf("($%d,$%d,$%d,$%d,'group_admin','2020-01-01')",
			base+1, base+2, base+3, base+4))
		grantArgs = append(grantArgs, grantID, tenantA, adminM, orgA)
	}
	run(t, conn, "INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name) VALUES "+
		strings.Join(organizationValues, ","), organizationArgs...)
	run(t, conn, "INSERT INTO departments (id,tenant_id,organization_id,code,name) VALUES "+
		strings.Join(departmentValues, ","), departmentArgs...)
	run(t, conn, "INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from) VALUES "+
		strings.Join(grantValues, ","), grantArgs...)

	organizations, truncated, err := svc.ListManagedOrganizations(ctx, identity())
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(organizations) != 200 {
		t.Fatalf("organizations: truncated=%v len=%d", truncated, len(organizations))
	}
	departments, truncated, err := svc.ListManagedDepartments(ctx, identity(), orgA)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(departments) != 200 {
		t.Fatalf("departments: truncated=%v len=%d", truncated, len(departments))
	}
	grants, truncated, err := svc.ListMembershipAdminGrants(ctx, identity(), adminM)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(grants) != 200 {
		t.Fatalf("grants: truncated=%v len=%d", truncated, len(grants))
	}
}
