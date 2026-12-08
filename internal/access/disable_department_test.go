package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	// depDisableChildID is a child of depA, used to prove disabling does not reparent.
	depDisableChildID = "00000000-0000-4000-8000-000000000252"
	// depDisableOrgBID belongs to orgB in tenantB and must stay invisible.
	depDisableOrgBID = "00000000-0000-4000-8000-000000000253"
	// depDisableUnknownID matches no row at all.
	depDisableUnknownID = "00000000-0000-4000-8000-000000000254"
	// depDisableDisabledOrgID sits inside the disabled organization.
	depDisableDisabledOrgID = "00000000-0000-4000-8000-000000000255"
)

// seedDepartmentDisable adds the departments the disable cases need: a child of
// depA, a department of the foreign-tenant organization, and a department inside
// the disabled organization created by seedDepartmentCreate.
func seedDepartmentDisable(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name) VALUES ($1,$2,$3,'company','add','停用公司二')",
		deptCreateDisabledOrgID, tenantA, legalA)
	run(t, conn, "UPDATE organizations SET status='disabled' WHERE tenant_id=$1 AND id=$2", tenantA, deptCreateDisabledOrgID)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,parent_id,code,name)
VALUES ($1,$2,$3,$4,'rd-child','研发子组')`, depDisableChildID, tenantA, orgA, depA)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,code,name)
VALUES ($1,$2,$3,'db','B 部门')`, depDisableOrgBID, tenantB, orgB)
	run(t, conn, `INSERT INTO departments (id,tenant_id,organization_id,code,name)
VALUES ($1,$2,$3,'ad-dept','停用公司部门')`, depDisableDisabledOrgID, tenantA, deptCreateDisabledOrgID)
}

// tsPtr boxes a timestamp literal for a nullable timestamptz parameter.
func tsPtr(s string) *string { return &s }

// seedDepartmentAssignment attaches depA to personM with the given status and
// effective interval. Both bounds are bound as timestamptz parameters, and a nil
// to means the assignment is open-ended.
func seedDepartmentAssignment(t *testing.T, conn *pgx.Conn, status, from string, to *string) {
	t.Helper()
	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,effective_to,is_primary,status)
VALUES ($1,$2,$3,$4,$5,$6,$7,false,$8)`,
		"00000000-0000-4000-8000-000000000256", tenantA, personM, orgA, depA, from, to, status)
}

func departmentStatus(t *testing.T, conn *pgx.Conn, id string) string {
	t.Helper()
	var status string
	if err := conn.QueryRow(context.Background(),
		"SELECT status FROM departments WHERE tenant_id=$1 AND id=$2", tenantA, id).Scan(&status); err != nil {
		t.Fatalf("load department %s: %v", id, err)
	}
	return status
}

func departmentParent(t *testing.T, conn *pgx.Conn, id string) *string {
	t.Helper()
	var parent *string
	if err := conn.QueryRow(context.Background(),
		"SELECT parent_id FROM departments WHERE tenant_id=$1 AND id=$2", tenantA, id).Scan(&parent); err != nil {
		t.Fatalf("load parent of department %s: %v", id, err)
	}
	return parent
}

// latestDisableDenyReason returns the reason of the most recent department_disable
// deny, so the tests pin the decision rather than just the error class.
func latestDisableDenyReason(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var reason string
	err := conn.QueryRow(context.Background(), `
SELECT reason FROM audit_events WHERE tenant_id=$1 AND action='department_disable' AND outcome='deny'
ORDER BY id DESC LIMIT 1`, tenantA).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("no department_disable deny recorded")
	}
	if err != nil {
		t.Fatal(err)
	}
	return reason
}

func TestDisableDepartmentRetiresActiveDepartmentAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depA); got != "disabled" {
		t.Fatalf("department status: got %q want disabled", got)
	}
	// The organization row and the rest of the department shape are untouched.
	var orgStatus string
	if err := conn.QueryRow(context.Background(),
		"SELECT status FROM organizations WHERE tenant_id=$1 AND id=$2", tenantA, orgA).Scan(&orgStatus); err != nil {
		t.Fatal(err)
	}
	if orgStatus != "active" {
		t.Fatalf("organization status changed to %q", orgStatus)
	}
	if parent := departmentParent(t, conn, depA); parent != nil {
		t.Fatalf("department gained a parent: %v", *parent)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 1 {
		t.Fatalf("allow audits: got %d want 1", got)
	}
	if got := auditCount(t, conn, "department_disable", "deny"); got != 0 {
		t.Fatalf("deny audits: got %d want 0", got)
	}
}

func TestDisableDepartmentRefusesOpenAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentAssignment(t, conn, "active", "2026-09-01", nil)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("open assignment: want ErrConflict, got %v", err)
	}
	if got := departmentStatus(t, conn, depA); got != "active" {
		t.Fatalf("refused disable changed status to %q", got)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
	if reason := latestDisableDenyReason(t, conn); reason != "open_assignments" {
		t.Fatalf("deny reason: got %q want open_assignments", reason)
	}
	// The assignment is left exactly as seeded: no cascading end.
	var status, to string
	if err := conn.QueryRow(context.Background(), `
SELECT status, coalesce(effective_to::text,'NULL') FROM user_departments WHERE tenant_id=$1 AND department_id=$2`,
		tenantA, depA).Scan(&status, &to); err != nil {
		t.Fatal(err)
	}
	if status != "active" || to != "NULL" {
		t.Fatalf("assignment was rewritten: status=%q effective_to=%q", status, to)
	}
}

func TestDisableDepartmentRefusesFutureAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	// Starts after the fixed operation time: retiring the department would strand it.
	seedDepartmentAssignment(t, conn, "active", "2026-09-29 10:00:00+00", nil)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("future assignment: want ErrConflict, got %v", err)
	}
	if got := departmentStatus(t, conn, depA); got != "active" {
		t.Fatalf("refused disable changed status to %q", got)
	}
}

func TestDisableDepartmentRefusesSuspendedAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	// suspended is not 'ended': the row still references the department.
	seedDepartmentAssignment(t, conn, "suspended", "2026-09-01", nil)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("suspended assignment: want ErrConflict, got %v", err)
	}
	if got := departmentStatus(t, conn, depA); got != "active" {
		t.Fatalf("refused disable changed status to %q", got)
	}
}

func TestDisableDepartmentAllowsOnceAssignmentsEnded(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	// An ended row is historically closed and does not block retirement.
	seedDepartmentAssignment(t, conn, "ended", "2026-09-01", tsPtr("2026-09-20"))
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depA); got != "disabled" {
		t.Fatalf("department status: got %q want disabled", got)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 1 {
		t.Fatalf("allow audits: got %d want 1", got)
	}
}

func TestDisableDepartmentLeavesChildIntact(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentDisable(t, conn)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	// No cascade: the child keeps its parent link and stays assignable-looking.
	if parent := departmentParent(t, conn, depDisableChildID); parent == nil || *parent != depA {
		t.Fatalf("child parent changed: %v", parent)
	}
	if got := departmentStatus(t, conn, depDisableChildID); got != "active" {
		t.Fatalf("child status: got %q want active", got)
	}
}

func TestDisableDepartmentBlocksFurtherAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	// The point of retiring a department: no new assignment may name it.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("assign into retired department: want ErrNotFound, got %v", err)
	}
}

func TestDisableDepartmentOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	if got := departmentStatus(t, conn, depA); got != "disabled" {
		t.Fatalf("department status: got %q want disabled", got)
	}
}

func TestDisableDepartmentOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	// depOrgA2ID lives in orgA2, outside the acting scope.
	if err := svc.DisableDepartment(context.Background(), identity(), depOrgA2ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope department: want ErrNotFound, got %v", err)
	}
	if got := departmentStatus(t, conn, depOrgA2ID); got != "active" {
		t.Fatalf("out-of-scope disable changed status to %q", got)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestDisableDepartmentWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("no grant: want ErrNotFound, got %v", err)
	}
	if got := departmentStatus(t, conn, depA); got != "active" {
		t.Fatalf("ungranted disable changed status to %q", got)
	}
}

func TestDisableDepartmentRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	for _, bad := range []access.TrustedIdentity{
		{},
		{TenantID: tenantA},
		{TenantID: tenantA, UserID: adminA},
		{TenantID: tenantA, UserID: adminA, ActingMembershipID: depDisableUnknownID},
		{TenantID: tenantB, UserID: adminA, ActingMembershipID: adminM},
	} {
		if err := svc.DisableDepartment(context.Background(), bad, depA); !errors.Is(err, access.ErrInvalidIdentity) {
			t.Fatalf("identity %+v: want ErrInvalidIdentity, got %v", bad, err)
		}
	}
	// Whitespace-only and empty targets are refused before any transaction.
	for _, target := range []string{"", "   "} {
		if err := svc.DisableDepartment(context.Background(), identity(), target); !errors.Is(err, access.ErrInvalidIdentity) {
			t.Fatalf("target %q: want ErrInvalidIdentity, got %v", target, err)
		}
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestDisableDepartmentHidesUnknownAndForeignTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentDisable(t, conn)
	svc := credentialService(conn)

	if err := svc.DisableDepartment(context.Background(), identity(), depDisableUnknownID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown department: want ErrNotFound, got %v", err)
	}
	// depDisableOrgBID belongs to tenantB and is unreachable from tenantA.
	if err := svc.DisableDepartment(context.Background(), identity(), depDisableOrgBID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant department: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestDisableDepartmentRefusesAlreadyDisabled(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	// depDisabledID is seeded as disabled: a no-op retirement is refused.
	if err := svc.DisableDepartment(context.Background(), identity(), depDisabledID); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("already disabled: want ErrConflict, got %v", err)
	}
	if reason := latestDisableDenyReason(t, conn); reason != "not_active" {
		t.Fatalf("deny reason: got %q want not_active", reason)
	}
	// Disabling twice in a row is refused the same way.
	if err := svc.DisableDepartment(context.Background(), identity(), depA); err != nil {
		t.Fatal(err)
	}
	if err := svc.DisableDepartment(context.Background(), identity(), depA); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("second disable: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_disable", "allow"); got != 1 {
		t.Fatalf("allow audits: got %d want 1", got)
	}
}

func TestDisableDepartmentRefusesWhenOrganizationDisabled(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentDisable(t, conn)
	svc := credentialService(conn)

	disabledOrgDept := depDisableDisabledOrgID
	if err := svc.DisableDepartment(context.Background(), identity(), disabledOrgDept); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("department of disabled organization: want ErrConflict, got %v", err)
	}
	if got := departmentStatus(t, conn, disabledOrgDept); got != "active" {
		t.Fatalf("refused disable changed status to %q", got)
	}
	if reason := latestDisableDenyReason(t, conn); reason != "org_not_active" {
		t.Fatalf("deny reason: got %q want org_not_active", reason)
	}
}
