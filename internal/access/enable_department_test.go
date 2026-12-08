package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	// depEnableChildOfDisabledID hangs under the disabled depDisabledID.
	depEnableChildOfDisabledID = "00000000-0000-4000-8000-000000000257"
	// depEnableDisabledOrgID sits inside the disabled organization.
	depEnableDisabledOrgID = "00000000-0000-4000-8000-000000000258"
	// depEnableUnknownID matches no row at all.
	depEnableUnknownID = "00000000-0000-4000-8000-000000000259"
	// depEnableForeignID belongs to orgB in tenantB.
	depEnableForeignID = "00000000-0000-4000-8000-000000000260"
	// depEnableAssignmentID is the ended assignment used to prove no resurrection.
	depEnableAssignmentID = "00000000-0000-4000-8000-000000000261"
)

// seedDepartmentEnable adds the departments the enable cases need on top of
// seedDepartmentTargets: a child of the disabled department, one inside the
// disabled organization, and one in the foreign-tenant organization.
func seedDepartmentEnable(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	seedDepartmentCreate(t, conn)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,parent_id,code,name,status)
VALUES ($1,$2,$3,$4,'rd-grandchild','研发孙组','disabled')`, depEnableChildOfDisabledID, tenantA, orgA, depDisabledID)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,code,name)
VALUES ($1,$2,$3,'ad-dept','停用公司部门')`, depEnableDisabledOrgID, tenantA, deptCreateDisabledOrgID)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,code,name)
VALUES ($1,$2,$3,'bf','B 部门二')`, depEnableForeignID, tenantB, orgB)
}

func latestEnableDenyReason(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var reason string
	err := conn.QueryRow(context.Background(), `
SELECT reason FROM audit_events WHERE tenant_id=$1 AND action='department_enable' AND outcome='deny'
ORDER BY id DESC LIMIT 1`, tenantA).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("no department_enable deny recorded")
	}
	if err != nil {
		t.Fatal(err)
	}
	return reason
}

func TestEnableDepartmentRestoresRetiredDepartmentAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	// depDisabledID is seeded disabled and has no parent.
	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depDisabledID); got != "active" {
		t.Fatalf("department status: got %q want active", got)
	}
	if got := auditCount(t, conn, "department_enable", "allow"); got != 1 {
		t.Fatalf("allow audits: got %d want 1", got)
	}
	if got := auditCount(t, conn, "department_enable", "deny"); got != 0 {
		t.Fatalf("deny audits: got %d want 0", got)
	}
	// Round trip: disable then enable leaves the department active again.
	if err := svc.DisableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depDisabledID); got != "active" {
		t.Fatalf("after round trip: got %q want active", got)
	}
}

func TestEnableDepartmentRefusesActiveDepartment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	// depA is active: a no-op enable is refused.
	if err := svc.EnableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("already active: want ErrConflict, got %v", err)
	}
	if reason := latestEnableDenyReason(t, conn); reason != "not_active" {
		t.Fatalf("deny reason: got %q want not_active", reason)
	}
	if got := auditCount(t, conn, "department_enable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestEnableDepartmentRefusesWhenParentRetired(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEnable(t, conn)
	svc := credentialService(conn)

	// depDisabledID is retired: its child must not come back into service first.
	if err := svc.EnableDepartment(context.Background(), identity(), depEnableChildOfDisabledID); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("retired parent: want ErrConflict, got %v", err)
	}
	if got := departmentStatus(t, conn, depEnableChildOfDisabledID); got != "disabled" {
		t.Fatalf("refused enable changed status to %q", got)
	}
	if reason := latestEnableDenyReason(t, conn); reason != "parent_not_active" {
		t.Fatalf("deny reason: got %q want parent_not_active", reason)
	}
	// Re-enabling the parent first unblocks the child, top down.
	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnableDepartment(context.Background(), identity(), depEnableChildOfDisabledID); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depEnableChildOfDisabledID); got != "active" {
		t.Fatalf("child after parent restored: got %q want active", got)
	}
}

func TestEnableDepartmentRefusesWhenOrganizationDisabled(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEnable(t, conn)
	// Put the department of the disabled organization into the retired state.
	run(t, conn, "UPDATE departments SET status='disabled' WHERE tenant_id=$1 AND id=$2", tenantA, depEnableDisabledOrgID)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depEnableDisabledOrgID); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("department of disabled organization: want ErrConflict, got %v", err)
	}
	if reason := latestEnableDenyReason(t, conn); reason != "org_not_active" {
		t.Fatalf("deny reason: got %q want org_not_active", reason)
	}
	if got := departmentStatus(t, conn, depEnableDisabledOrgID); got != "disabled" {
		t.Fatalf("refused enable changed status to %q", got)
	}
}

func TestEnableDepartmentDoesNotResurrectEndedAssignments(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,effective_to,is_primary,status)
VALUES ($1,$2,$3,$4,$5,'2026-09-01','2026-09-20',false,'ended')`,
		depEnableAssignmentID, tenantA, personM, orgA, depDisabledID)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	// The historical row stays ended; enabling the department does not rewrite history.
	var status, to string
	if err := conn.QueryRow(context.Background(), `
SELECT status, coalesce(effective_to::text,'NULL') FROM user_departments WHERE tenant_id=$1 AND id=$2`,
		tenantA, depEnableAssignmentID).Scan(&status, &to); err != nil {
		t.Fatal(err)
	}
	if status != "ended" || to == "NULL" {
		t.Fatalf("ended assignment was rewritten: status=%q effective_to=%q", status, to)
	}
}

func TestEnableDepartmentRestoresAssignability(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	// While retired, the department cannot be named by a new assignment.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depDisabledID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("assign into retired department: want ErrNotFound, got %v", err)
	}
	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	// Restored: the same assignment now succeeds.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depDisabledID,
	}); err != nil {
		t.Fatalf("assign after enable: %v", err)
	}
}

func TestEnableDepartmentOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depDisabledID); got != "active" {
		t.Fatalf("department status: got %q want active", got)
	}
}

func TestEnableDepartmentOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	seedDepartmentEnable(t, conn)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depOrgA2ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope department: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_enable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestEnableDepartmentWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depDisabledID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("no grant: want ErrNotFound, got %v", err)
	}
	if got := departmentStatus(t, conn, depDisabledID); got != "disabled" {
		t.Fatalf("ungranted enable changed status to %q", got)
	}
}

func TestEnableDepartmentRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	for _, bad := range []access.TrustedIdentity{
		{},
		{TenantID: tenantA},
		{TenantID: tenantA, UserID: adminA},
		{TenantID: tenantA, UserID: adminA, ActingMembershipID: depEnableUnknownID},
		{TenantID: tenantB, UserID: adminA, ActingMembershipID: adminM},
	} {
		if err := svc.EnableDepartment(context.Background(), bad, depDisabledID); !errors.Is(err, access.ErrInvalidIdentity) {
			t.Fatalf("identity %+v: want ErrInvalidIdentity, got %v", bad, err)
		}
	}
	for _, target := range []string{"", "   "} {
		if err := svc.EnableDepartment(context.Background(), identity(), target); !errors.Is(err, access.ErrInvalidIdentity) {
			t.Fatalf("target %q: want ErrInvalidIdentity, got %v", target, err)
		}
	}
	if got := auditCount(t, conn, "department_enable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestEnableDepartmentHidesUnknownAndForeignTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEnable(t, conn)
	svc := credentialService(conn)

	if err := svc.EnableDepartment(context.Background(), identity(), depEnableUnknownID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown department: want ErrNotFound, got %v", err)
	}
	if err := svc.EnableDepartment(context.Background(), identity(), depEnableForeignID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant department: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_enable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}
