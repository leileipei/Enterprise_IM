package localauth_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leileipei/Enterprise_IM/internal/credential"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
)

// loginTestEnv builds an isolated schema (migrations applied) and returns both a
// single connection for sequential setup/assertions and a pool whose every
// connection inherits the same search_path, so concurrent Login calls each run
// in their own transaction against the test schema.
func loginTestEnv(t *testing.T) (*pgx.Conn, *pgxpool.Pool) {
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
		conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		conn.Close(context.Background())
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

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(c context.Context, pc *pgx.Conn) error {
		_, err := pc.Exec(c, "SET search_path TO "+schema+", public")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return conn, pool
}

// setFailedAttempts presets the failed_attempts counter so a test can start a
// lockout mid-window.
func setFailedAttempts(t *testing.T, conn *pgx.Conn, tenantID, userID string, failed int) {
	t.Helper()
	run(t, conn, "UPDATE user_credentials SET failed_attempts=$3 WHERE tenant_id=$1 AND user_id=$2 AND kind='password'", tenantID, userID, failed)
}

func credentialStatus(t *testing.T, conn *pgx.Conn, tenantID, userID string) string {
	t.Helper()
	var status string
	err := conn.QueryRow(context.Background(),
		"SELECT status FROM user_credentials WHERE tenant_id=$1 AND user_id=$2 AND kind='password'",
		tenantID, userID).Scan(&status)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func TestLoginSuccessClearsCounter(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	setFailedAttempts(t, conn, tenantA, userA, 3)
	id, err := service(conn).Login(context.Background(), tenantA, empA, goodPass)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if id.UserID != userA {
		t.Fatalf("unexpected identity: %+v", id)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 0 || locked != nil {
		t.Fatalf("success should clear counter: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginFreshCredentialSuccess(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	if _, err := service(conn).Login(context.Background(), tenantA, empA, goodPass); err != nil {
		t.Fatalf("login on fresh credential: %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 0 || locked != nil {
		t.Fatalf("fresh success left state: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginWrongPasswordIncrementsBelowThreshold(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	if _, err := service(conn).Login(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 1 {
		t.Fatalf("expected failed_attempts=1, got %d", failed)
	}
	if locked != nil {
		t.Fatalf("below threshold must not lock: locked_until=%v", locked)
	}
}

func TestLoginLocksAtThresholdAndBlocksCorrectPassword(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	svc := service(conn)
	svc.MaxFailedAttempts = 3
	for i := 0; i < 3; i++ {
		if _, err := svc.Login(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
			t.Fatalf("attempt %d: expected ErrInvalidCredentials, got %v", i+1, err)
		}
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 3 {
		t.Fatalf("expected failed_attempts=3 at threshold, got %d", failed)
	}
	if locked == nil {
		t.Fatalf("reaching threshold must set locked_until")
	}
	if st := credentialStatus(t, conn, tenantA, userA); st != "active" {
		t.Fatalf("lockout must not change credential status, got %q", st)
	}
	if _, err := svc.Login(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrAccountLocked) {
		t.Fatalf("expected ErrAccountLocked while locked, got %v", err)
	}
	failed2, locked2 := credentialRow(t, conn, tenantA, userA)
	if failed2 != 3 || locked2 == nil {
		t.Fatalf("locked attempt must not mutate state: failed_attempts=%d locked_until=%v", failed2, locked2)
	}
}

func TestLoginSucceedsAfterLockExpires(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	now := fixedMoment
	svc := localauth.Service{DB: conn, Now: func() time.Time { return now }, MaxFailedAttempts: 1, LockDuration: 15 * time.Minute}
	if _, err := svc.Login(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("first wrong password: %v", err)
	}
	if _, err := svc.Login(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrAccountLocked) {
		t.Fatalf("expected lock after 1 failure, got %v", err)
	}
	now = fixedMoment.Add(16 * time.Minute)
	if _, err := svc.Login(context.Background(), tenantA, empA, goodPass); err != nil {
		t.Fatalf("login after lock expiry: %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 0 || locked != nil {
		t.Fatalf("post-expiry success must clear state: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginFrozenUserWrongPasswordDoesNotWrite(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userFrozen, goodPass, "active", nil)
	if _, err := service(conn).Login(context.Background(), tenantA, empFrozen, "wrong-password"); !errors.Is(err, localauth.ErrAccountDisabled) {
		t.Fatalf("expected ErrAccountDisabled, got %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userFrozen)
	if failed != 0 || locked != nil {
		t.Fatalf("disabled user must not advance counter: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginUnknownUserDoesNotWrite(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	if _, err := service(conn).Login(context.Background(), tenantA, "NOPE", goodPass); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestLoginWithoutCredentialDoesNotWrite(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	if _, err := service(conn).Login(context.Background(), tenantA, empNoCred, goodPass); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestLoginMalformedHashDoesNotWrite(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	run(t, conn, "INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password','not-a-valid-hash','active')", tenantA, userA)
	if _, err := service(conn).Login(context.Background(), tenantA, empA, goodPass); !errors.Is(err, localauth.ErrCredentialUnavailable) {
		t.Fatalf("expected ErrCredentialUnavailable, got %v", err)
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 0 || locked != nil {
		t.Fatalf("unavailable credential must not advance counter: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginDefaultThresholdIsFive(t *testing.T) {
	conn, _ := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	svc := localauth.Service{DB: conn, Now: func() time.Time { return fixedMoment }}
	for i := 0; i < 4; i++ {
		if _, err := svc.Login(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
			t.Fatalf("attempt %d: expected ErrInvalidCredentials, got %v", i+1, err)
		}
	}
	failed, locked := credentialRow(t, conn, tenantA, userA)
	if failed != 4 || locked != nil {
		t.Fatalf("4 failures must not lock at default threshold 5: failed_attempts=%d locked_until=%v", failed, locked)
	}
	if _, err := svc.Login(context.Background(), tenantA, empA, "wrong-password"); !errors.Is(err, localauth.ErrInvalidCredentials) {
		t.Fatalf("5th attempt: expected ErrInvalidCredentials, got %v", err)
	}
	failed, locked = credentialRow(t, conn, tenantA, userA)
	if failed != 5 || locked == nil {
		t.Fatalf("5th failure must lock at default threshold: failed_attempts=%d locked_until=%v", failed, locked)
	}
}

func TestLoginConcurrentWrongPasswordHasNoLostUpdates(t *testing.T) {
	conn, pool := loginTestEnv(t)
	seedLocalAuth(t, conn)
	setCredential(t, conn, tenantA, userA, goodPass, "active", nil)
	// High threshold so the counter never locks mid-test and the assertion is
	// purely "no lost updates under concurrent FOR UPDATE serialization".
	svc := localauth.Service{DB: pool, Now: func() time.Time { return fixedMoment }, MaxFailedAttempts: 1000}
	const n = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			svc.Login(context.Background(), tenantA, empA, "wrong-password")
		}()
	}
	close(start)
	wg.Wait()
	failed, _ := credentialRow(t, conn, tenantA, userA)
	if failed != n {
		t.Fatalf("expected failed_attempts=%d with no lost updates, got %d", n, failed)
	}
}

func TestLoginInputValidation(t *testing.T) {
	svc := localauth.Service{}
	cases := []struct{ tenant, emp, pass string }{
		{"", empA, goodPass},
		{tenantA, "", goodPass},
		{tenantA, empA, ""},
		{tenantA, empA, strings.Repeat("a", credential.MaxPasswordBytes+1)},
	}
	for _, c := range cases {
		if _, err := svc.Login(context.Background(), c.tenant, c.emp, c.pass); !errors.Is(err, localauth.ErrInvalidCredentials) {
			t.Fatalf("input (%q,%q,%d) expected ErrInvalidCredentials, got %v", c.tenant, c.emp, len(c.pass), err)
		}
	}
}