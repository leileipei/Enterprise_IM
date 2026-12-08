package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

func TestCreateUserProvisionsMembershipCredentialAndAudit(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	userID, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A100",
		DisplayName:      "新同事",
		Title:            "工程师",
		InitialPassword:  strongPassword,
	})
	if err != nil {
		t.Fatal(err)
	}

	var employeeNo, displayName, status string
	if err := conn.QueryRow(context.Background(),
		"SELECT global_employee_no,display_name,status FROM users WHERE tenant_id=$1 AND id=$2", tenantA, userID).
		Scan(&employeeNo, &displayName, &status); err != nil {
		t.Fatalf("load created user: %v", err)
	}
	if employeeNo != "A100" || displayName != "新同事" || status != "active" {
		t.Fatalf("unexpected user row: %q %q %q", employeeNo, displayName, status)
	}

	var orgID string
	var title *string
	var isPrimary bool
	var memStatus string
	if err := conn.QueryRow(context.Background(),
		"SELECT organization_id,title,is_primary,status FROM user_organizations WHERE tenant_id=$1 AND user_id=$2", tenantA, userID).
		Scan(&orgID, &title, &isPrimary, &memStatus); err != nil {
		t.Fatalf("load membership: %v", err)
	}
	if orgID != orgA || !isPrimary || memStatus != "active" || title == nil || *title != "工程师" {
		t.Fatalf("unexpected membership: %q %v %q %v", orgID, isPrimary, memStatus, title)
	}

	hash, credStatus, _, _, _ := storedCredential(t, conn, userID)
	if credStatus != "active" || hash == strongPassword {
		t.Fatalf("unexpected credential: %q", credStatus)
	}
	if ok, err := credential.VerifyPassword(strongPassword, hash); err != nil || !ok {
		t.Fatalf("credential does not verify: %v %v", ok, err)
	}

	if got := auditCount(t, conn, "user_create", "allow"); got != 1 {
		t.Fatalf("expected one allow audit, got %d", got)
	}
}

func TestCreateUserWithoutPasswordSkipsCredential(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	userID, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A101",
		DisplayName:      "无口令同事",
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM user_credentials WHERE tenant_id=$1 AND user_id=$2", tenantA, userID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected no credential, got %d", count)
	}
}

func TestCreateUserScopedAdminCanCreateInScopeButNotOutside(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A102",
		DisplayName:      "范围内",
	}); err != nil {
		t.Fatalf("in-scope create failed: %v", err)
	}
	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA2,
		GlobalEmployeeNo: "A103",
		DisplayName:      "范围外",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope create: want ErrNotFound, got %v", err)
	}
}

func TestCreateUserWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)

	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A104",
		DisplayName:      "无授权",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("ungranted create: want ErrNotFound (nothing visible), got %v", err)
	}
}

func TestCreateUserRejectsInvalidActingIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	id := identity()
	id.ActingMembershipID = personM
	if _, err := svc.CreateUser(context.Background(), id, access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A107",
		DisplayName:      "外来会员",
	}); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("foreign acting membership: want ErrInvalidIdentity, got %v", err)
	}
}

func TestCreateUserRejectsDuplicateEmployeeNo(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A001",
		DisplayName:      "冲突",
	}); !errors.Is(err, access.ErrEmployeeNoTaken) {
		t.Fatalf("duplicate employee no: want ErrEmployeeNoTaken, got %v", err)
	}
}

func TestCreateUserRejectsUnknownOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   "00000000-0000-4000-8000-000000000999",
		GlobalEmployeeNo: "A105",
		DisplayName:      "幽灵组织",
	}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown org: want ErrNotFound, got %v", err)
	}
}

func TestCreateUserRejectsShortPasswordAndInvalidRequest(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "A106",
		DisplayName:      "短口令",
		InitialPassword:  tooShortPassword,
	}); !errors.Is(err, access.ErrPasswordTooShort) {
		t.Fatalf("short password: want ErrPasswordTooShort, got %v", err)
	}
	if _, err := svc.CreateUser(context.Background(), identity(), access.CreateUserRequest{
		OrganizationID:   orgA,
		GlobalEmployeeNo: "",
		DisplayName:      "缺工号",
	}); !errors.Is(err, access.ErrInvalidRequest) {
		t.Fatalf("missing employee no: want ErrInvalidRequest, got %v", err)
	}
}
