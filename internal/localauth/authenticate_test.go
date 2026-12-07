package localauth_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/credential"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
)

const (
	tenantA     = "00000000-0000-4000-8000-000000000301"
	tenantB     = "00000000-0000-4000-8000-000000000302"
	userA       = "00000000-0000-4000-8000-000000000311"
	userFrozen  = "00000000-0000-4000-8000-000000000312"
	userNoCred  = "00000000-0000-4000-8000-000000000313"
	userB       = "00000000-0000-4000-8000-000000000314"
	empA        = "LA001"
	empFrozen   = "LA002"
	empNoCred   = "LA003"
	empB     = "LB001"
	goodPass = "Str0ng-Passw0rd!"
)

var fixedMoment = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func testDB(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("IM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set IM_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("im_localauth_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		conn.Close(ctx)
	})
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"../../db/migrations/000001_group_foundation.up.sql",
		"../../db/migrations/000027_user_credentials.up.sql",
	} {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.PgConn().Exec(ctx, string(migration)).ReadAll(); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func run(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func seedLocalAuth(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO tenants (id,code,name) VALUES ($1,'la','集团 A'),($2,'lb','集团 B')", tenantA, tenantB)
	run(t, conn, `INSERT INTO users (id,tenant_id,global_employee_no,display_name,status) VALUES
		($1,$2,$3,'本地甲','active'),
		($4,$2,$5,'冻结乙','frozen'),
		($6,$2,$7,'无凭据丙','active'),
		($8,$9,$10,'本地丁','active')`,
		userA, tenantA, empA, userFrozen, empFrozen, userNoCred, empNoCred, userB, tenantB, empB)
}

func setCredential(t *testing.T, conn *pgx.Conn, tenantID, userID, password, status string, lockedUntil *time.Time) {
	t.Helper()
	hash, err := credential.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status,locked_until)
		VALUES ($1,$2,'password',$3,$4,$5)`, tenantID, userID, hash, status, lockedUntil)
}

func service(conn *pgx.Conn) localauth.Service {
	return localauth.Service{DB: conn, Now: func() time.Time { return fixedMoment }}
}

func credentialRow(t *testing.T, conn *pgx.Conn, tenantID, userID string) (failed int, locked *time.Time) {
	t.Helper()
	err := conn.QueryRow(context.Background(),
		"SELECT failed_attempts,locked_until FROM user_credentials WHERE tenant_id=$1 AND user_id=$2 AND kind='password'",
		tenantID, userID).Scan(&failed, &locked)
	if err != nil {
		t.Fatal(err)
	}
	return failed, locked
}

func TestAuthenticateSuccess(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	id, err := service(conn).Authenticate(context.Background(), tenantA, empA, goodPass)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if id.TenantID != tenantA || id.UserID != userA || id.GlobalEmployeeNo != empA || id.DisplayName != "本地甲" {
		t.Fatalf("unexpected identity: %+v", id)
	}
}

func TestAuthenticateWrongPassword(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestAuthenticateUnknownUser(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, "NOPE", goodPass); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestAuthenticateIsTenantScoped(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantB, userB, goodPass, "active", nil)
	// Same employee number space, but the user lives in tenant B: looking them up
	// under tenant A must not authenticate.
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empB, goodPass); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("cross-tenant lookup allowed: %v", err)
	}
	// Under the correct tenant the same credential authenticates.
	if id, err := service(conn).Authenticate(context.Background(), tenantB, empB, goodPass); err != nil || id.UserID != userB {
		t.Fatalf("correct-tenant authenticate failed: id=%+v err=%v", id, err)
	}
}

func TestAuthenticateWithoutCredential(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empNoCred, goodPass); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestAuthenticateFrozenUser(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userFrozen, goodPass, "active", nil)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empFrozen, goodPass); !errors.Is(err, localauth.ErrAccountDisabled) {
		t.Fatalf("expected ErrAccountDisabled, got %v", err)
	}
}

func TestAuthenticateDisabledCredential(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "disabled", nil)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrAccountDisabled) {
		t.Fatalf("expected ErrAccountDisabled, got %v", err)
	}
}

func TestAuthenticateLockedCredential(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	future := fixedMoment.Add(15 * time.Minute)
	setCredential(t, conn, tenantA, userA, goodPass, "active", &future)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrAccountLocked) {
		t.Fatalf("expected ErrAccountLocked, got %v", err)
	}
}

func TestAuthenticateExpiredLockProceeds(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	past := fixedMoment.Add(-15 * time.Minute)
	setCredential(t, conn, tenantA, userA, goodPass, "active", &past)
	if id, err := service(conn).Authenticate(context.Background(), tenantA, empA, goodPass); err != nil || id.UserID != userA {
		t.Fatalf("expired lock should not block a correct password: id=%+v err=%v", id, err)
	}
}

func TestAuthenticateMalformedHash(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	run(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password','not-a-valid-hash','active')", tenantA, userA)
	if _, err := service(conn).Authenticate(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrCredentialUnavailable) {
		t.Fatalf("expected ErrCredentialUnavailable, got %v", err)
	}
}

func TestAuthenticateDoesNotWrite(t *testing.T) {
	conn := testDB(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	svc := service(conn)
	if _, err := svc.Authenticate(context.Background(), tenantA, empA, goodPass); err != nil {
		t.Fatalf("success authenticate: %v", err)
	}
	if _, err := svc.Authenticate(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 0 || locked != nil {
		t.Fatalf("read-only contract violated: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestAuthenticateInputValidation(t *testing.T) {
	svc := localauth.Service{}
	cases := []struct{ tenant, emp, pass string }{
		{"", empA, goodPass},
		{tenantA, "", goodPass},
		{tenantA, empA, ""},
		{tenantA, empA, strings.Repeat("a", credential.MaxPasswordBytes+1)},
	}
	for _, c := range cases {
		if _, err := svc.Authenticate(context.Background(), c.tenant, c.emp, c.pass); !errors.Is(err, localauth.ErrInvalidCredentials) {
			t.Fatalf("input (%q,%q,%d) expected ErrInvalidCredentials, got %v", c.tenant, c.emp, len(c.pass), err)
		}
	}
}