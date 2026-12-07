package access_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

const (
	credGrantGroup   = "00000000-0000-4000-8000-000000000201"
	credGrantOrgA    = "00000000-0000-4000-8000-000000000202"
	credPersonC      = "00000000-0000-4000-8000-000000000210"
	credMembershipC  = "00000000-0000-4000-8000-000000000211"
	strongPassword   = "Str0ng-Passw0rd!"
	otherPassword    = "An0ther-Passw0rd!"
	tooShortPassword = "short"
)

// applyCredentialMigration brings the user_credentials table into the test
// schema. testDB applies a fixed subset of migrations that predates 000027, so
// credential tests apply it explicitly rather than widening the shared harness.
func applyCredentialMigration(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	migration, err := os.ReadFile("../../db/migrations/000027_user_credentials.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.PgConn().Exec(context.Background(), string(migration)).ReadAll(); err != nil {
		t.Fatal(err)
	}
}

func seedCredentialAdmin(t *testing.T, conn *pgx.Conn, role, scope string) {
	t.Helper()
	if role == "group_admin" {
		run(t, conn, "INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from) VALUES ($1,$2,$3,$4,'group_admin','2020-01-01')", credGrantGroup, tenantA, adminM, orgA)
		return
	}
	run(t, conn, "INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,effective_from) VALUES ($1,$2,$3,$4,'organization_admin',$5,'2020-01-01')", credGrantOrgA, tenantA, adminM, orgA, scope)
}

func credentialService(conn *pgx.Conn) access.Service {
	return access.Service{DB: conn, Now: func() time.Time { return fixedTime }}
}

func storedCredential(t *testing.T, conn *pgx.Conn, userID string) (hash, status string, failed int, locked *time.Time, updated time.Time) {
	t.Helper()
	err := conn.QueryRow(context.Background(),
		"SELECT secret_hash,status,failed_attempts,locked_until,password_updated_at FROM user_credentials WHERE tenant_id=$1 AND user_id=$2 AND kind='password'",
		tenantA, userID).Scan(&hash, &status, &failed, &locked, &updated)
	if err != nil {
		t.Fatalf("load credential for %s: %v", userID, err)
	}
	return hash, status, failed, locked, updated
}

func auditCount(t *testing.T, conn *pgx.Conn, action, outcome string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action=$2 AND outcome=$3", tenantA, action, outcome).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestSetUserPasswordStoresVerifiableHashAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), personA, strongPassword); err != nil {
		t.Fatalf("set password: %v", err)
	}
	hash, status, failed, locked, updated := storedCredential(t, conn, personA)
	if status != "active" || failed != 0 || locked != nil {
		t.Fatalf("unexpected credential state: status=%s failed=%d locked=%v", status, failed, locked)
	}
	if !updated.Equal(fixedTime) {
		t.Fatalf("password_updated_at=%v want %v", updated, fixedTime)
	}
	if hash == strongPassword || !strings.HasPrefix(hash, credential.Algorithm+"$") {
		t.Fatalf("stored value is not a self-describing hash: %q", hash)
	}
	if ok, err := credential.VerifyPassword(strongPassword, hash); err != nil || !ok {
		t.Fatalf("stored hash does not verify correct password: ok=%v err=%v", ok, err)
	}
	if ok, err := credential.VerifyPassword(otherPassword, hash); err != nil || ok {
		t.Fatalf("stored hash verified wrong password: ok=%v err=%v", ok, err)
	}
	if n := auditCount(t, conn, "credential_set", "allow"); n != 1 {
		t.Fatalf("credential_set allow audit count=%d want 1", n)
	}
}

func TestSetUserPasswordResetsAndClearsLockout(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	run(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status,failed_attempts,locked_until) VALUES ($1,$2,'password','pbkdf2-sha256$600000$AAAAAAAAAAAAAAAAAAAAAA==$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=','disabled',3,'2030-01-01T00:00:00Z')", tenantA, personA)
	if err := svc.SetUserPassword(context.Background(), identity(), personA, strongPassword); err != nil {
		t.Fatalf("reset password: %v", err)
	}
	hash, status, failed, locked, _ := storedCredential(t, conn, personA)
	if status != "active" || failed != 0 || locked != nil {
		t.Fatalf("reset did not re-enable and clear lockout: status=%s failed=%d locked=%v", status, failed, locked)
	}
	if ok, err := credential.VerifyPassword(strongPassword, hash); err != nil || !ok {
		t.Fatalf("reset hash does not verify: ok=%v err=%v", ok, err)
	}
}

func TestSetUserPasswordRejectsTooShort(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), personA, tooShortPassword); !errors.Is(err, access.ErrPasswordTooShort) {
		t.Fatalf("expected ErrPasswordTooShort, got %v", err)
	}
	var count int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM user_credentials WHERE tenant_id=$1", tenantA).Scan(&count); err != nil || count != 0 {
		t.Fatalf("short password stored a credential: count=%d err=%v", count, err)
	}
	if n := auditCount(t, conn, "credential_set", "deny"); n != 0 {
		t.Fatalf("short password produced %d deny audits, want 0 (rejected before transaction)", n)
	}
}

func TestSetUserPasswordCrossTenantDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), personB, strongPassword); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("cross-tenant target allowed: %v", err)
	}
	if n := auditCount(t, conn, "credential_set", "deny"); n != 1 {
		t.Fatalf("cross-tenant deny audit count=%d want 1", n)
	}
}

func TestSetUserPasswordOutOfOrganizationScopeDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	// personC lives in tenant A but only in orgA2; an orgA-scoped admin cannot manage.
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A003','越权目标')", credPersonC, tenantA)
	run(t, conn, "INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary) VALUES ($1,$2,$3,$4,'2020-01-01',true)", credMembershipC, tenantA, credPersonC, orgA2)
	seedCredentialAdmin(t, conn, "organization_admin", orgA)
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), credPersonC, strongPassword); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope target allowed: %v", err)
	}
	var count int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM user_credentials WHERE tenant_id=$1", tenantA).Scan(&count); err != nil || count != 0 {
		t.Fatalf("out-of-scope set stored a credential: count=%d err=%v", count, err)
	}
	if n := auditCount(t, conn, "credential_set", "deny"); n != 1 {
		t.Fatalf("out-of-scope deny audit count=%d want 1", n)
	}
}

func TestSetUserPasswordInactiveTargetDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	run(t, conn, "UPDATE users SET status='frozen' WHERE id=$1", personA)
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), personA, strongPassword); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("inactive target allowed: %v", err)
	}
	if n := auditCount(t, conn, "credential_set", "deny"); n != 1 {
		t.Fatalf("inactive target deny audit count=%d want 1", n)
	}
}

func TestSetUserPasswordInvalidActingIdentity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	id := identity()
	id.ActingMembershipID = personM
	if err := svc.SetUserPassword(context.Background(), id, personA, strongPassword); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("foreign acting membership accepted: %v", err)
	}
	run(t, conn, "UPDATE users SET status='frozen' WHERE id=$1", adminA)
	if err := svc.SetUserPassword(context.Background(), identity(), personA, strongPassword); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("frozen administrator accepted: %v", err)
	}
}

func TestDisableUserCredentialDisablesAndAudits(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.SetUserPassword(context.Background(), identity(), personA, strongPassword); err != nil {
		t.Fatalf("set password: %v", err)
	}
	if err := svc.DisableUserCredential(context.Background(), identity(), personA); err != nil {
		t.Fatalf("disable credential: %v", err)
	}
	_, status, _, _, _ := storedCredential(t, conn, personA)
	if status != "disabled" {
		t.Fatalf("credential status=%s want disabled", status)
	}
	if n := auditCount(t, conn, "credential_disable", "allow"); n != 1 {
		t.Fatalf("credential_disable allow audit count=%d want 1", n)
	}
}

func TestDisableUserCredentialAbsentDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.DisableUserCredential(context.Background(), identity(), personA); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for absent credential, got %v", err)
	}
	if n := auditCount(t, conn, "credential_disable", "deny"); n != 1 {
		t.Fatalf("absent credential deny audit count=%d want 1", n)
	}
}

func TestDisableUserCredentialOutOfScopeDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	run(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password','pbkdf2-sha256$600000$AAAAAAAAAAAAAAAAAAAAAA==$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=','active')", tenantB, personB)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)

	if err := svc.DisableUserCredential(context.Background(), identity(), personB); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("cross-tenant disable allowed: %v", err)
	}
	var status string
	if err := conn.QueryRow(context.Background(), "SELECT status FROM user_credentials WHERE tenant_id=$1 AND user_id=$2", tenantB, personB).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Fatalf("cross-tenant disable mutated credential: status=%s", status)
	}
}

func TestUserCredentialDatabaseConstraintsHold(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	reject(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash) VALUES ($1,$2,'totp','x')", tenantA, personA)
	reject(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash) VALUES ($1,$2,'password','   ')", tenantA, personA)
	reject(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,failed_attempts) VALUES ($1,$2,'password','h',-1)", tenantA, personA)
	reject(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password','h','locked_out')", tenantA, personA)
	// Cross-tenant FK: a tenant-A user id paired with tenant-B must not satisfy the FK.
	reject(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash) VALUES ($1,$2,'password','h')", tenantB, personA)
}

func TestUserCredentialMigrationRollsBackAndReapplies(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	ctx := context.Background()
	down, err := os.ReadFile("../../db/migrations/000027_user_credentials.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.PgConn().Exec(ctx, string(down)).ReadAll(); err != nil {
		t.Fatal(err)
	}
	var name *string
	if err := conn.QueryRow(ctx, "SELECT to_regclass('user_credentials')::text").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != nil {
		t.Fatalf("user_credentials remains after down migration: %s", *name)
	}
	applyCredentialMigration(t, conn)
	run(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash) VALUES ($1,$2,'password','h')", tenantA, personA)
}