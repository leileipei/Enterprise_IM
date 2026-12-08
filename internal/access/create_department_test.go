package access_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	deptCreateVirtualOrgID  = "00000000-0000-4000-8000-000000000249"
	deptCreateDisabledOrgID = "00000000-0000-4000-8000-000000000250"
	deptCreateUnknownID     = "00000000-0000-4000-8000-000000000251"
)

// seedDepartmentCreate adds the two organizations the department creation cases
// need beyond seedAccess: a virtual group and a disabled company, both in tenantA.
func seedDepartmentCreate(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name) VALUES ($1,$2,NULL,'virtual_group','vg','虚拟组'),($3,$2,$4,'company','ad','停用公司')",
		deptCreateVirtualOrgID, tenantA, deptCreateDisabledOrgID, legalA)
	run(t, conn, "UPDATE organizations SET status='disabled' WHERE tenant_id=$1 AND id=$2", tenantA, deptCreateDisabledOrgID)
}

func createdDepartmentRow(t *testing.T, conn *pgx.Conn, id string) (orgID string, parentID *string, code, name, status string) {
	t.Helper()
	err := conn.QueryRow(context.Background(), `
SELECT organization_id,parent_id,code,name,status FROM departments WHERE tenant_id=$1 AND id=$2`, tenantA, id).
		Scan(&orgID, &parentID, &code, &name, &status)
	if err != nil {
		t.Fatalf("load department %s: %v", id, err)
	}
	return orgID, parentID, code, name, status
}

func departmentCount(t *testing.T, conn *pgx.Conn, orgID string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM departments WHERE tenant_id=$1 AND organization_id=$2", tenantA, orgID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestCreateDepartmentStoresActiveDepartmentAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	departmentID, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	})
	if err != nil {
		t.Fatal(err)
	}
	orgID, parentID, code, name, status := createdDepartmentRow(t, conn, departmentID)
	if orgID != orgA || parentID != nil || code != "rd" || name != "研发部" || status != "active" {
		t.Fatalf("unexpected department: %q parent=%v %q %q %q", orgID, parentID, code, name, status)
	}
	if got := auditCount(t, conn, "department_create", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestCreateDepartmentTrimsCodeAndName(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	departmentID, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: " " + orgA + " ",
		Code:           "  rd  ",
		Name:           "  研发部  ",
		ParentID:       " " + depA + " ",
	})
	if err != nil {
		t.Fatal(err)
	}
	orgID, parentID, code, name, _ := createdDepartmentRow(t, conn, departmentID)
	if orgID != orgA || parentID == nil || *parentID != depA || code != "rd" || name != "研发部" {
		t.Fatalf("untrimmed values stored: %q parent=%v %q %q", orgID, parentID, code, name)
	}
}

func TestCreateDepartmentUnderActiveParent(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	departmentID, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd-backend",
		Name:           "后端组",
		ParentID:       depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, parentID, _, _, _ := createdDepartmentRow(t, conn, departmentID)
	if parentID == nil || *parentID != depA {
		t.Fatalf("parent not stored: %v", parentID)
	}
}

func TestCreateDepartmentOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	}); err != nil {
		t.Fatalf("in-scope creation: %v", err)
	}
}

func TestCreateDepartmentOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	// orgA2 belongs to the same tenant but sits outside the granted scope: it must
	// be hidden rather than disclosed as existing.
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA2,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope creation: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_create", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
	if got := auditCount(t, conn, "department_create", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
	if got := departmentCount(t, conn, orgA2); got != 0 {
		t.Fatalf("out-of-scope creation stored a department, got %d", got)
	}
}

func TestCreateDepartmentWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("zero-grant creation: want ErrNotFound, got %v", err)
	}
}

func TestCreateDepartmentRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	bad := access.TrustedIdentity{TenantID: tenantA, UserID: adminA, ActingMembershipID: deptCreateUnknownID}
	if _, err := svc.CreateDepartment(context.Background(), bad, access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("bad identity: want ErrInvalidIdentity, got %v", err)
	}
}

func TestCreateDepartmentRejectsInvalidRequestShapes(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)
	longCode := strings.Repeat("c", 65)
	longName := strings.Repeat("n", 201)

	cases := []access.CreateDepartmentRequest{
		{OrganizationID: "", Code: "rd", Name: "研发部"},
		{OrganizationID: orgA, Code: "", Name: "研发部"},
		{OrganizationID: orgA, Code: "rd", Name: ""},
		{OrganizationID: orgA, Code: "   ", Name: "研发部"},
		{OrganizationID: orgA, Code: longCode, Name: "研发部"},
		{OrganizationID: orgA, Code: "rd", Name: longName},
		{OrganizationID: orgA, Code: "rd", Name: "研发\x00部"},
	}
	for _, req := range cases {
		if _, err := svc.CreateDepartment(context.Background(), identity(), req); !errors.Is(err, access.ErrInvalidRequest) {
			t.Fatalf("shape %+v: want ErrInvalidRequest, got %v", req, err)
		}
	}
	if got := auditCount(t, conn, "department_create", "deny"); got != 0 {
		t.Fatalf("shape rejection must not audit, got %d deny", got)
	}
	if got := departmentCount(t, conn, orgA); got != 1 {
		t.Fatalf("shape rejection stored a department, got %d rows in orgA", got)
	}
}

func TestCreateDepartmentHidesVirtualOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	// A virtual group can never hold members and therefore could never hold an
	// assignable department; it is hidden like an out-of-scope organization.
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: deptCreateVirtualOrgID,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("virtual organization: want ErrNotFound, got %v", err)
	}
	if got := departmentCount(t, conn, deptCreateVirtualOrgID); got != 0 {
		t.Fatalf("virtual organization stored a department, got %d", got)
	}
}

func TestCreateDepartmentHidesDisabledOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: deptCreateDisabledOrgID,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("disabled organization: want ErrNotFound, got %v", err)
	}
	if got := departmentCount(t, conn, deptCreateDisabledOrgID); got != 0 {
		t.Fatalf("disabled organization stored a department, got %d", got)
	}
}

func TestCreateDepartmentHidesForeignTenantOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	// orgB belongs to tenant B: not reachable from tenant A at all.
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgB,
		Code:           "rd",
		Name:           "研发部",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant organization: want ErrNotFound, got %v", err)
	}
}

func TestCreateDepartmentRejectsUnknownOrForeignParent(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd-child",
		Name:           "研发子组",
		ParentID:       deptCreateUnknownID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown parent: want ErrNotFound, got %v", err)
	}
	// depOrgA2ID exists but belongs to orgA2, so it is not a parent inside orgA.
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd-child",
		Name:           "研发子组",
		ParentID:       depOrgA2ID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("cross-organisation parent: want ErrNotFound, got %v", err)
	}
	// Baseline is 2: seedAccess stores depA and seedDepartmentTargets stores the disabled department.
	if got := departmentCount(t, conn, orgA); got != 2 {
		t.Fatalf("refused parents stored departments, got %d rows in orgA", got)
	}
}

func TestCreateDepartmentRejectsDisabledParent(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd-child",
		Name:           "研发子组",
		ParentID:       depDisabledID,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("disabled parent: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_create", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestCreateDepartmentRejectsDuplicateCode(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研究院",
	}); !errors.Is(err, access.ErrDepartmentCodeTaken) {
		t.Fatalf("duplicate code: want ErrDepartmentCodeTaken, got %v", err)
	}
	// The UNIQUE constraint covers disabled rows too: a retired code stays taken.
	run(t, conn, "UPDATE departments SET status='disabled' WHERE tenant_id=$1 AND organization_id=$2 AND code='rd'", tenantA, orgA)
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研究院",
	}); !errors.Is(err, access.ErrDepartmentCodeTaken) {
		t.Fatalf("disabled code reuse: want ErrDepartmentCodeTaken, got %v", err)
	}
	if got := auditCount(t, conn, "department_create", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
	// Baseline is 1 (seedAccess depA); only the accepted create may add a row.
	if got := departmentCount(t, conn, orgA); got != 2 {
		t.Fatalf("expected only the accepted create stored in orgA, got %d", got)
	}
}

func TestCreateDepartmentAllowsSameCodeInAnotherOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentCreate(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA,
		Code:           "rd",
		Name:           "研发部",
	}); err != nil {
		t.Fatal(err)
	}
	// The code is unique per organization, so the same code is free in orgA2.
	if _, err := svc.CreateDepartment(context.Background(), identity(), access.CreateDepartmentRequest{
		OrganizationID: orgA2,
		Code:           "rd",
		Name:           "研发部 A2",
	}); err != nil {
		t.Fatalf("same code in another organization: %v", err)
	}
	if got := departmentCount(t, conn, orgA2); got != 1 {
		t.Fatalf("expected one stored department in orgA2, got %d", got)
	}
}
