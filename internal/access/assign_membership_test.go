package access_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	assignPerson    = "00000000-0000-4000-8000-000000000220"
	assignVirtualID = "00000000-0000-4000-8000-000000000221"
	assignUnknownID = "00000000-0000-4000-8000-000000000299"
)

// seedAssignTarget adds a fresh active user in tenant A with no memberships, so
// an assignment is always a genuinely new membership rather than an overlap.
func seedAssignTarget(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A003','新任职人员')", assignPerson, tenantA)
}

func assignMembershipRow(t *testing.T, conn *pgx.Conn, membershipID string) (userID, orgID, title string, isPrimary bool, status string, from time.Time, to *time.Time) {
	t.Helper()
	err := conn.QueryRow(context.Background(), `
SELECT user_id,organization_id,COALESCE(title,''),is_primary,status,effective_from,effective_to
FROM user_organizations WHERE tenant_id=$1 AND id=$2`, tenantA, membershipID).
		Scan(&userID, &orgID, &title, &isPrimary, &status, &from, &to)
	if err != nil {
		t.Fatalf("load membership %s: %v", membershipID, err)
	}
	return userID, orgID, title, isPrimary, status, from, to
}

func TestAssignMembershipCreatesNonPrimaryMembershipAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	svc := credentialService(conn)

	membershipID, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
		Title:          "顾问",
	})
	if err != nil {
		t.Fatal(err)
	}
	userID, orgID, title, isPrimary, status, from, to := assignMembershipRow(t, conn, membershipID)
	if userID != assignPerson || orgID != orgA || title != "顾问" || isPrimary || status != "active" || !from.Equal(fixedTime) || to != nil {
		t.Fatalf("unexpected membership: %q %q %q primary=%v %q from=%v to=%v", userID, orgID, title, isPrimary, status, from, to)
	}
	if got := auditCount(t, conn, "membership_assign", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestAssignMembershipStoresEffectiveTo(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	svc := credentialService(conn)
	end := fixedTime.Add(720 * time.Hour)

	membershipID, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
		EffectiveTo:    &end,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _, _, _, to := assignMembershipRow(t, conn, membershipID)
	if to == nil || !to.Equal(end) {
		t.Fatalf("effective_to not stored: %v", to)
	}
}

func TestAssignMembershipOrganizationAdminWithinScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedAssignTarget(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
	}); err != nil {
		t.Fatalf("in-scope assign: %v", err)
	}
}

func TestAssignMembershipOrganizationAdminOutOfScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	seedAssignTarget(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA2,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope assign: want ErrNotFound, got %v", err)
	}
	if got := auditCount(t, conn, "membership_assign", "deny"); got != 1 {
		t.Fatalf("expected one deny audit, got %d", got)
	}
}

func TestAssignMembershipWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedAssignTarget(t, conn)
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("zero-grant assign: want ErrNotFound, got %v", err)
	}
}

func TestAssignMembershipRejectsInvalidIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	svc := credentialService(conn)

	bad := access.TrustedIdentity{TenantID: tenantA, UserID: adminA, ActingMembershipID: "00000000-0000-4000-8000-000000000298"}
	if _, err := svc.AssignMembership(context.Background(), bad, access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
	}); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("bad identity: want ErrInvalidIdentity, got %v", err)
	}
}

func TestAssignMembershipRejectsInvalidRequestShapes(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	svc := credentialService(conn)
	past := fixedTime.Add(-time.Hour)

	cases := []access.AssignMembershipRequest{
		{UserID: "", OrganizationID: orgA},
		{UserID: assignPerson, OrganizationID: ""},
		{UserID: assignPerson, OrganizationID: orgA, Title: strings.Repeat("x", 101)},
		{UserID: assignPerson, OrganizationID: orgA, EffectiveTo: &past},
	}
	for _, req := range cases {
		if _, err := svc.AssignMembership(context.Background(), identity(), req); !errors.Is(err, access.ErrInvalidRequest) {
			t.Fatalf("shape %+v: want ErrInvalidRequest, got %v", req, err)
		}
	}
}

func TestAssignMembershipRejectsUnknownOrVirtualOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	run(t, conn, "INSERT INTO organizations (id,tenant_id,org_type,code,name) VALUES ($1,$2,'virtual_group','vg','虚拟组')", assignVirtualID, tenantA)
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgB,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign-tenant org: want ErrNotFound, got %v", err)
	}
	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: assignVirtualID,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("virtual org: want ErrNotFound, got %v", err)
	}
}

func TestAssignMembershipRejectsUnknownUser(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignUnknownID,
		OrganizationID: orgA,
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown user: want ErrNotFound, got %v", err)
	}
}

func TestAssignMembershipRejectsInactiveUser(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	seedAssignTarget(t, conn)
	run(t, conn, "UPDATE users SET status='frozen' WHERE tenant_id=$1 AND id=$2", tenantA, assignPerson)
	svc := credentialService(conn)

	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         assignPerson,
		OrganizationID: orgA,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("inactive user: want ErrConflict, got %v", err)
	}
}

func TestAssignMembershipRejectsOverlappingMembership(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	// personA already holds an active primary membership in orgA and a secondary
	// one in orgA2; either target overlaps and must be refused.
	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         personA,
		OrganizationID: orgA,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("overlapping primary: want ErrConflict, got %v", err)
	}
	if _, err := svc.AssignMembership(context.Background(), identity(), access.AssignMembershipRequest{
		UserID:         personA,
		OrganizationID: orgA2,
	}); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("overlapping secondary: want ErrConflict, got %v", err)
	}
}
