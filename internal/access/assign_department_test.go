package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	depOrgA2ID          = "00000000-0000-4000-8000-000000000236"
	depDisabledID       = "00000000-0000-4000-8000-000000000237"
	deptUnknownID       = "00000000-0000-4000-8000-000000000238"
	memberUnknownID     = "00000000-0000-4000-8000-000000000239"
	deptBoundedUserID   = "00000000-0000-4000-8000-000000000232"
	deptEndedUserID     = "00000000-0000-4000-8000-000000000233"
	deptBoundedMemberID = "00000000-0000-4000-8000-000000000234"
	deptEndedMemberID   = "00000000-0000-4000-8000-000000000235"
)

// seedDepartmentTargets adds the departments and memberships the department
// assignment cases need: a department in orgA2 (cross-organisation), a disabled
// department in orgA, a membership in orgA with a bounded effective_to, and an
// ended membership in orgA.
func seedDepartmentTargets(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO departments (id,tenant_id,organization_id,code,name) VALUES ($1,$2,$3,'a2d','部门 A2'),($4,$2,$5,'ad','停用部门')",
		depOrgA2ID, tenantA, orgA2, depDisabledID, orgA)
	run(t, conn, "UPDATE departments SET status='disabled' WHERE tenant_id=$1 AND id=$2", tenantA, depDisabledID)
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A004','限期任职人员'),($3,$2,'A005','已终止任职人员')",
		deptBoundedUserID, tenantA, deptEndedUserID)
	run(t, conn, `INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,effective_to,is_primary,status)
VALUES ($1,$2,$3,$4,'2020-01-01',$5,false,'active'),($6,$2,$7,$4,'2024-01-01','2025-01-01',false,'ended')`,
		deptBoundedMemberID, tenantA, deptBoundedUserID, orgA, fixedTime.Add(48*time.Hour), deptEndedMemberID, deptEndedUserID)
}

func userDepartmentRow(t *testing.T, conn *pgx.Conn, id string) (membershipID, orgID, departmentID string, isPrimary bool, status string, from time.Time, to *time.Time) {
	t.Helper()
	err := conn.QueryRow(context.Background(), `
SELECT user_organization_id,organization_id,department_id,is_primary,status,effective_from,effective_to
FROM user_departments WHERE tenant_id=$1 AND id=$2`, tenantA, id).
		Scan(&membershipID, &orgID, &departmentID, &isPrimary, &status, &from, &to)
	if err != nil {
		t.Fatalf("load user_department %s: %v", id, err)
	}
	return membershipID, orgID, departmentID, isPrimary, status, from, to
}

func TestAssignDepartmentCreatesNonPrimaryAssignmentAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	membershipID, orgID, departmentID, isPrimary, status, from, to := userDepartmentRow(t, conn, assignmentID)
	if membershipID != personM || orgID != orgA || departmentID != depA || isPrimary || status != "active" || !from.Equal(fixedTime) || to != nil {
		t.Fatalf("unexpected assignment: %q %q %q primary=%v %q from=%v to=%v", membershipID, orgID, departmentID, isPrimary, status, from, to)
	}
	if got := auditCount(t, conn, "department_assign", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestAssignDepartmentStoresEffectiveTo(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)
	end := fixedTime.Add(24 * time.Hour)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
		EffectiveTo:  &end,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _, _, _, to := userDepartmentRow(t, conn, assignmentID)
	if to == nil || !to.Equal(end) {
		t.Fatalf("effective_to not stored: %v", to)
	}
}

func TestAssignDepartmentOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); err != nil {
		t.Fatalf("in-scope assignment: %v", err)
	}
}

func TestAssignDepartmentOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	// personM2 is personA's membership in orgA2, outside the granted scope: the
	// membership must be hidden rather than disclosed as existing.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM2,
		DepartmentID: depOrgA2ID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope assignment: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_assign", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
	if got := auditCount(t, conn, "department_assign", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestAssignDepartmentWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("zero-grant assignment: want ErrNotFound, got %v", err)
	}
}

func TestAssignDepartmentRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	bad := access.TrustedIdentity{TenantID: tenantA, UserID: adminA, ActingMembershipID: deptUnknownID}
	if _, err := svc.AssignDepartment(context.Background(), bad, access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("bad identity: want ErrInvalidIdentity, got %v", err)
	}
}

func TestAssignDepartmentRejectsInvalidRequestShapes(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)
	past := fixedTime.Add(-time.Hour)

	cases := []access.AssignDepartmentRequest{
		{MembershipID: "", DepartmentID: depA},
		{MembershipID: personM, DepartmentID: ""},
		{MembershipID: " " + personM, DepartmentID: " " + depA, EffectiveTo: &past},
	}
	for _, req := range cases {
		if _, err := svc.AssignDepartment(context.Background(), identity(), req); !errors.Is(err, access.ErrInvalidRequest) {
			t.Fatalf("shape %+v: want ErrInvalidRequest, got %v", req, err)
		}
	}
	if got := auditCount(t, conn, "department_assign", "deny"); got != 0 {
		t.Fatalf("shape rejection must not audit, got %d deny", got)
	}
}

func TestAssignDepartmentRejectsUnknownOrForeignMembership(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: memberUnknownID,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown membership: want ErrNotFound, got %v", err)
	}
	// personBM belongs to tenant B; it is not visible from tenant A at all.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personBM,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant membership: want ErrNotFound, got %v", err)
	}
}

func TestAssignDepartmentRejectsUnknownOrForeignDepartment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: deptUnknownID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown department: want ErrNotFound, got %v", err)
	}
	// A department of another organisation, and a disabled one, are both hidden.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depOrgA2ID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("cross-organisation department: want ErrNotFound, got %v", err)
	}
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depDisabledID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("disabled department: want ErrNotFound, got %v", err)
	}
}

func TestAssignDepartmentRejectsEndedMembership(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: deptEndedMemberID,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("ended membership: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_assign", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestAssignDepartmentRequiresContainedInterval(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)
	beyond := fixedTime.Add(720 * time.Hour)

	// The bounded membership ends at fixedTime+48h: an open-ended assignment and
	// one ending later are both refused before the containment trigger fires.
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: deptBoundedMemberID,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("open-ended inside bounded membership: want ErrConflict, got %v", err)
	}
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: deptBoundedMemberID,
		DepartmentID: depA,
		EffectiveTo:  &beyond,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("interval exceeding membership: want ErrConflict, got %v", err)
	}
	// An interval that fits is accepted.
	inside := fixedTime.Add(24 * time.Hour)
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: deptBoundedMemberID,
		DepartmentID: depA,
		EffectiveTo:  &inside,
	}); err != nil {
		t.Fatalf("contained interval: %v", err)
	}
}

func TestAssignDepartmentRejectsDuplicateDepartment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("duplicate department: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_assign", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
	var rows int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM user_departments WHERE tenant_id=$1", tenantA).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("expected one stored assignment, got %d", rows)
	}
}
