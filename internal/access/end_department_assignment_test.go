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
	deptEndFutureUserID     = "00000000-0000-4000-8000-000000000240"
	deptEndFutureMember     = "00000000-0000-4000-8000-000000000241"
	deptEndFutureAssignment = "00000000-0000-4000-8000-000000000242"
	deptEndForeignDept      = "00000000-0000-4000-8000-000000000243"
	deptEndForeignAssign    = "00000000-0000-4000-8000-000000000244"
	deptEndSiblingDept      = "00000000-0000-4000-8000-000000000245"
	deptEndOrgA2Assignment  = "00000000-0000-4000-8000-000000000246"
	deptEndEndedAssignment  = "00000000-0000-4000-8000-000000000247"
	deptEndInvisibleAssign  = "00000000-0000-4000-8000-000000000248"
)

// seedDepartmentEndTargets adds the shapes the department-end cases need on top
// of seedAccess/seedDepartmentTargets: a sibling active department in orgA, an
// assignment that starts in the future, an assignment in another organisation,
// and one in another tenant.
func seedDepartmentEndTargets(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO departments (id,tenant_id,organization_id,code,name) VALUES ($1,$2,$3,'a2e','部门 A 第二')",
		deptEndSiblingDept, tenantA, orgA)
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A006','待入职人员')",
		deptEndFutureUserID, tenantA)
	run(t, conn, `INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,effective_to,is_primary,status)
VALUES ($1,$2,$3,$4,'2020-01-01',NULL,true,'active')`,
		deptEndFutureMember, tenantA, deptEndFutureUserID, orgA)
	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,is_primary,status)
VALUES ($1,$2,$3,$4,$5,$6,false,'active')`,
		deptEndFutureAssignment, tenantA, deptEndFutureMember, orgA, depA, fixedTime.Add(48*time.Hour))
	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,is_primary,status)
VALUES ($1,$2,$3,$4,$5,'2020-01-01',false,'active')`,
		deptEndOrgA2Assignment, tenantA, personM2, orgA2, depOrgA2ID)
	// A department and an assignment inside tenant B: not visible from tenant A.
	run(t, conn, "INSERT INTO departments (id,tenant_id,organization_id,code,name) VALUES ($1,$2,$3,'bd','部门 B')",
		deptEndForeignDept, tenantB, orgB)
	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,is_primary,status)
VALUES ($1,$2,$3,$4,$5,'2020-01-01',false,'active')`,
		deptEndForeignAssign, tenantB, personBM, orgB, deptEndForeignDept)
}

// endService closes assignments one hour after the fixed clock that created
// them: an assignment starts at effective_from = now, and closing at that same
// instant would produce an empty interval.
func endService(conn *pgx.Conn) access.Service {
	return access.Service{DB: conn, Now: func() time.Time { return fixedTime.Add(time.Hour) }}
}

func TestEndDepartmentAssignmentClosesOpenAssignmentAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)
	at := fixedTime.Add(time.Hour)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), assignmentID); err != nil {
		t.Fatal(err)
	}
	membershipID, orgID, departmentID, isPrimary, status, from, to := userDepartmentRow(t, conn, assignmentID)
	if membershipID != personM || orgID != orgA || departmentID != depA || isPrimary || status != "ended" || !from.Equal(fixedTime) || to == nil || !to.Equal(at) {
		t.Fatalf("unexpected assignment: %q %q %q primary=%v %q from=%v to=%v", membershipID, orgID, departmentID, isPrimary, status, from, to)
	}
	var membershipStatus string
	var membershipTo *time.Time
	if err := conn.QueryRow(context.Background(), `SELECT status,effective_to FROM user_organizations WHERE tenant_id=$1 AND id=$2`, tenantA, personM).
		Scan(&membershipStatus, &membershipTo); err != nil {
		t.Fatal(err)
	}
	if membershipStatus != "active" || membershipTo != nil {
		t.Fatalf("parent membership changed: %q to=%v", membershipStatus, membershipTo)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
	if got := auditCount(t, conn, "department_end", "deny"); got != 0 {
		t.Fatalf("expected no deny audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentRewritesBoundedEffectiveTo(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)
	far := fixedTime.Add(24 * time.Hour)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
		EffectiveTo:  &far,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), assignmentID); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, _, _, to := userDepartmentRow(t, conn, assignmentID)
	if to == nil || !to.Equal(fixedTime.Add(time.Hour)) {
		t.Fatalf("bounded effective_to not shortened to operation time: %v", to)
	}
}

func TestEndDepartmentAssignmentOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), assignmentID); err != nil {
		t.Fatalf("in-scope end: %v", err)
	}
}

func TestEndDepartmentAssignmentOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)

	// deptEndOrgA2Assignment sits in orgA2, outside the granted scope: the
	// assignment must be hidden rather than disclosed as existing.
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), deptEndOrgA2Assignment); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope end: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_end", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,is_primary,status)
VALUES ($1,$2,$3,$4,$5,'2020-01-01',false,'active')`,
		deptEndInvisibleAssign, tenantA, personM, orgA, depA)
	if err := svc.EndDepartmentAssignment(context.Background(), identity(), deptEndInvisibleAssign); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("zero-grant end: want ErrNotFound, got %v", err)
	}
}

func TestEndDepartmentAssignmentRejectsInvalidIdentityAndEmptyTarget(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	bad := access.TrustedIdentity{TenantID: tenantA, UserID: adminA, ActingMembershipID: deptUnknownID}
	if err := svc.EndDepartmentAssignment(context.Background(), bad, personM); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("bad identity: want ErrInvalidIdentity, got %v", err)
	}
	// An unusable acting membership is an authorization failure and is audited.
	if got := auditCount(t, conn, "department_end", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
	if err := svc.EndDepartmentAssignment(context.Background(), identity(), ""); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("empty target: want ErrInvalidIdentity, got %v", err)
	}
	// A missing target never reaches the database, so it adds no audit.
	if got := auditCount(t, conn, "department_end", "deny"); got != 1 {
		t.Fatalf("empty target must not audit, got %d deny", got)
	}
}

func TestEndDepartmentAssignmentHidesUnknownOrForeignAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	if err := svc.EndDepartmentAssignment(context.Background(), identity(), deptUnknownID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown assignment: want ErrNotFound, got %v", err)
	}
	// deptEndForeignAssign belongs to tenant B; it is not visible from tenant A.
	if err := svc.EndDepartmentAssignment(context.Background(), identity(), deptEndForeignAssign); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant assignment: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "department_end", "deny"); got != 2 {
		t.Fatalf("expected two deny audits, got %d", got)
	}
}

func TestEndDepartmentAssignmentRejectsDuplicateEnd(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), assignmentID); err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), assignmentID); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("duplicate end: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
	if got := auditCount(t, conn, "department_end", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentRejectsAlreadyEndedAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)

	run(t, conn, `INSERT INTO user_departments (id,tenant_id,user_organization_id,organization_id,department_id,effective_from,effective_to,is_primary,status)
VALUES ($1,$2,$3,$4,$5,'2020-01-01',$6,false,'ended')`,
		deptEndEndedAssignment, tenantA, personM, orgA, depA, fixedTime.Add(-time.Hour))
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), deptEndEndedAssignment); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("already ended: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentRejectsNotYetStartedAssignment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	// deptEndFutureAssignment starts at fixedTime+48h: closing it now is refused
	// rather than leaving a future interval behind.
	if err := svc.EndDepartmentAssignment(context.Background(), identity(), deptEndFutureAssignment); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("future assignment: want ErrConflict, got %v", err)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentRefusesCloseAtStartInstant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The assignment starts at the operation time. Closing it at that same instant
	// would need effective_to = effective_from, which the table's CHECK forbids, so
	// it surfaces as a conflict instead of a silent zero-row update.
	if err := svc.EndDepartmentAssignment(context.Background(), identity(), assignmentID); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("close at start instant: want ErrConflict, got %v", err)
	}
	_, _, _, _, status, _, to := userDepartmentRow(t, conn, assignmentID)
	if status != "active" || to != nil {
		t.Fatalf("refused close must not modify the row: %q to=%v", status, to)
	}
	if got := auditCount(t, conn, "department_end", "allow"); got != 0 {
		t.Fatalf("expected no allow audit, got %d", got)
	}
}

func TestEndDepartmentAssignmentLeavesSiblingsIntact(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)

	closedID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	keptID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: deptEndSiblingDept,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndDepartmentAssignment(context.Background(), identity(), closedID); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, status, from, to := userDepartmentRow(t, conn, keptID)
	if status != "active" || !from.Equal(fixedTime) || to != nil {
		t.Fatalf("sibling assignment changed: %q from=%v to=%v", status, from, to)
	}
	var assignmentCount int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM user_departments WHERE tenant_id=$1 AND user_organization_id=$2", tenantA, personM).Scan(&assignmentCount); err != nil {
		t.Fatal(err)
	}
	if assignmentCount != 2 {
		t.Fatalf("expected two stored assignments, got %d", assignmentCount)
	}
}

func TestEndMembershipEndsDepartmentAssignments(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedDepartmentTargets(t, conn)
	seedDepartmentEndTargets(t, conn)
	svc := credentialService(conn)
	at := fixedTime.Add(time.Hour)

	// deptBoundedMemberID belongs to another person and ends at fixedTime+48h, so
	// its assignment must carry a bounded effective_to. Ending that membership must
	// close the assignment without touching the administrator's own.
	bounded := fixedTime.Add(24 * time.Hour)
	assignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: deptBoundedMemberID,
		DepartmentID: depA,
		EffectiveTo:  &bounded,
	})
	if err != nil {
		t.Fatal(err)
	}
	adminAssignmentID, err := svc.AssignDepartment(context.Background(), identity(), access.AssignDepartmentRequest{
		MembershipID: personM,
		DepartmentID: depA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := endService(conn).EndMembership(context.Background(), identity(), deptBoundedMemberID); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, status, _, to := userDepartmentRow(t, conn, assignmentID)
	if status != "ended" || to == nil || !to.Equal(at) {
		t.Fatalf("assignment not closed with parent: %q to=%v", status, to)
	}
	if _, _, _, _, adminStatus, _, _ := userDepartmentRow(t, conn, adminAssignmentID); adminStatus != "active" {
		t.Fatalf("unrelated assignment changed: %q", adminStatus)
	}
}
