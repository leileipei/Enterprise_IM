package access_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	statusOutUser = "00000000-0000-4000-8000-000000000180"
	statusOutMem  = "00000000-0000-4000-8000-000000000181"
)

func userStatus(t *testing.T, conn *pgx.Conn, userID string) string {
	t.Helper()
	var status string
	if err := conn.QueryRow(context.Background(),
		"SELECT status FROM users WHERE tenant_id=$1 AND id=$2", tenantA, userID).Scan(&status); err != nil {
		t.Fatalf("load status for %s: %v", userID, err)
	}
	return status
}

func seedOutOfScopeUser(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A180','范围外人员')", statusOutUser, tenantA)
	run(t, conn, "INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary) VALUES ($1,$2,$3,$4,'2020-01-01',true)", statusOutMem, tenantA, statusOutUser, orgA2)
}

func TestSetUserStatusFreezeRestoreAndDepart(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusFrozen); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if got := userStatus(t, conn, personA); got != "frozen" {
		t.Fatalf("after freeze status=%s want frozen", got)
	}
	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusActive); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := userStatus(t, conn, personA); got != "active" {
		t.Fatalf("after restore status=%s want active", got)
	}
	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusDeparted); err != nil {
		t.Fatalf("depart: %v", err)
	}
	if got := userStatus(t, conn, personA); got != "departed" {
		t.Fatalf("after depart status=%s want departed", got)
	}
	if got := auditCount(t, conn, "user_update", "allow"); got != 3 {
		t.Fatalf("expected three allow audits, got %d", got)
	}
}

func TestSetUserStatusRejectsInvalidTransitions(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusActive); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("no-op active->active: want ErrConflict, got %v", err)
	}
	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusDeparted); err != nil {
		t.Fatalf("depart: %v", err)
	}
	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusActive); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("departed->active: want ErrConflict (terminal), got %v", err)
	}
	if got := auditCount(t, conn, "user_update", "deny"); got != 2 {
		t.Fatalf("expected two deny audits, got %d", got)
	}
}

func TestSetUserStatusRejectsUnknownStatus(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), personA, "suspended"); !errors.Is(err, access.ErrInvalidRequest) {
		t.Fatalf("unknown status: want ErrInvalidRequest, got %v", err)
	}
}

func TestSetUserStatusScopedAdminSeesOnlyScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedOutOfScopeUser(t, conn)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusFrozen); err != nil {
		t.Fatalf("in-scope freeze failed: %v", err)
	}
	if err := svc.SetUserStatus(context.Background(), identity(), statusOutUser, access.UserStatusFrozen); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope freeze: want ErrNotFound, got %v", err)
	}
	if got := userStatus(t, conn, statusOutUser); got != "active" {
		t.Fatalf("out-of-scope user changed: status=%s want active", got)
	}
}

func TestSetUserStatusWithoutGrantSeesNothing(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), personA, access.UserStatusFrozen); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("ungranted: want ErrNotFound, got %v", err)
	}
}

func TestSetUserStatusRejectsInvalidActingIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	id := identity()
	id.ActingMembershipID = personM
	if err := svc.SetUserStatus(context.Background(), id, personA, access.UserStatusFrozen); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("foreign acting membership: want ErrInvalidIdentity, got %v", err)
	}
}

func TestSetUserStatusUnknownTargetIsNotFound(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserStatus(context.Background(), identity(), "00000000-0000-4000-8000-000000000999", access.UserStatusFrozen); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown target: want ErrNotFound, got %v", err)
	}
}
