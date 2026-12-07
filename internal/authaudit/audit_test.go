package authaudit_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/authaudit"
	"github.com/leileipei/Enterprise_IM/internal/credential"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
)

const (
	tenantA  = "00000000-0000-4000-8000-000000000501"
	tenantB  = "00000000-0000-4000-8000-000000000502"
	userA    = "00000000-0000-4000-8000-000000000511"
	userB    = "00000000-0000-4000-8000-000000000512"
	empA     = "AA001"
	empB     = "AB001"
	goodPass = "Str0ng-Passw0rd!"
)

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
	schema := fmt.Sprintf("im_authaudit_%d", time.Now().UnixNano())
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
		"../../db/migrations/000028_auth_events.up.sql",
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

func seed(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO tenants (id,code,name) VALUES ($1,'aa','集团 A'),($2,'ab','集团 B')", tenantA, tenantB)
	run(t, conn, `INSERT INTO users (id,tenant_id,global_employee_no,display_name,status) VALUES
		($1,$2,$3,'审计甲','active'),
		($4,$5,$6,'审计乙','active')`,
		userA, tenantA, empA, userB, tenantB, empB)
	hash, err := credential.HashPassword(goodPass)
	if err != nil {
		t.Fatal(err)
	}
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password',$3,'active')`, tenantA, userA, hash)
}

// recordInTx records one event in its own committed transaction.
func recordInTx(t *testing.T, conn *pgx.Conn, ev authaudit.Event) error {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := authaudit.Record(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type row struct {
	tenantID   string
	userID     *string
	employeeNo string
	outcome    string
	hasTime    bool
}

func queryRow(t *testing.T, conn *pgx.Conn, outcome string) row {
	t.Helper()
	var r row
	err := conn.QueryRow(context.Background(),
		`SELECT tenant_id, user_id, attempted_employee_no, outcome, occurred_at IS NOT NULL
		 FROM auth_events WHERE outcome=$1`, outcome).
		Scan(&r.tenantID, &r.userID, &r.employeeNo, &r.outcome, &r.hasTime)
	if err != nil {
		t.Fatalf("query %s: %v", outcome, err)
	}
	return r
}

func TestRecordEachOutcome(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	outcomes := []authaudit.Outcome{
		authaudit.OutcomeSuccess,
		authaudit.OutcomeInvalidCredentials,
		authaudit.OutcomeDisabled,
		authaudit.OutcomeLocked,
		authaudit.OutcomeUnavailable,
	}
	for i, o := range outcomes {
		ev := authaudit.Event{TenantID: tenantA, UserID: userA, AttemptedEmployeeNo: fmt.Sprintf("emp-%d", i), Outcome: o}
		if err := recordInTx(t, conn, ev); err != nil {
			t.Fatalf("record %s: %v", o, err)
		}
	}
	for _, o := range outcomes {
		r := queryRow(t, conn, string(o))
		if r.tenantID != tenantA || r.employeeNo == "" || r.outcome != string(o) || !r.hasTime {
			t.Fatalf("unexpected row for %s: %+v", o, r)
		}
		if r.userID == nil || *r.userID != userA {
			t.Fatalf("expected user_id=%s for %s, got %v", userA, o, r.userID)
		}
	}
}

func TestRecordAllowsNullUserID(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	ev := authaudit.Event{TenantID: tenantA, UserID: "", AttemptedEmployeeNo: empA, Outcome: authaudit.OutcomeInvalidCredentials}
	if err := recordInTx(t, conn, ev); err != nil {
		t.Fatalf("record: %v", err)
	}
	r := queryRow(t, conn, string(authaudit.OutcomeInvalidCredentials))
	if r.userID != nil {
		t.Fatalf("expected NULL user_id for unresolved account, got %v", *r.userID)
	}
	if r.employeeNo != empA {
		t.Fatalf("expected attempted_employee_no=%s, got %s", empA, r.employeeNo)
	}
}

func TestRecordRejectsInvalidEvent(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	cases := []struct {
		name string
		ev   authaudit.Event
	}{
		{"empty tenant", authaudit.Event{TenantID: "", AttemptedEmployeeNo: empA, Outcome: authaudit.OutcomeSuccess}},
		{"empty employee no", authaudit.Event{TenantID: tenantA, AttemptedEmployeeNo: "", Outcome: authaudit.OutcomeSuccess}},
		{"blank employee no", authaudit.Event{TenantID: tenantA, AttemptedEmployeeNo: "   ", Outcome: authaudit.OutcomeSuccess}},
		{"unknown outcome", authaudit.Event{TenantID: tenantA, AttemptedEmployeeNo: empA, Outcome: authaudit.Outcome("exploded")}},
	}
	for _, c := range cases {
		ctx := context.Background()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = authaudit.Record(ctx, tx, c.ev)
		tx.Rollback(ctx)
		if !errors.Is(err, authaudit.ErrInvalidEvent) {
			t.Fatalf("%s: expected ErrInvalidEvent, got %v", c.name, err)
		}
	}
	var count int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM auth_events").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid events must not write, found %d rows", count)
	}
}

func TestRecordRejectsNilTx(t *testing.T) {
	if err := authaudit.Record(context.Background(), nil, authaudit.Event{TenantID: tenantA, AttemptedEmployeeNo: empA, Outcome: authaudit.OutcomeSuccess}); !errors.Is(err, authaudit.ErrInvalidEvent) {
		t.Fatalf("expected ErrInvalidEvent for nil tx, got %v", err)
	}
}

func TestRecordEnforcesTenantConsistentUserFK(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	// userB lives in tenantB; recording it under tenantA must violate the FK.
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ev := authaudit.Event{TenantID: tenantA, UserID: userB, AttemptedEmployeeNo: empB, Outcome: authaudit.OutcomeSuccess}
	recordErr := authaudit.Record(ctx, tx, ev)
	// End the aborted transaction before touching the base connection again.
	if rbErr := tx.Rollback(ctx); rbErr != nil {
		t.Fatal(rbErr)
	}
	if recordErr == nil {
		t.Fatal("expected FK violation for cross-tenant user_id")
	}
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM auth_events").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("cross-tenant event must not persist, found %d rows", count)
	}
}

func TestRecordRejectsUnknownUser(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ev := authaudit.Event{TenantID: tenantA, UserID: "00000000-0000-4000-8000-000000000999", AttemptedEmployeeNo: empA, Outcome: authaudit.OutcomeSuccess}
	if err := authaudit.Record(ctx, tx, ev); err == nil {
		t.Fatal("expected FK violation for unknown user_id")
	}
}

// TestLoginFlowRecordsOutcome exercises the real local-authentication flow and
// the outcome mapping the future login endpoint will perform: a successful login
// records a resolved success, a wrong password records an unresolved
// invalid_credentials attempt.
func TestLoginFlowRecordsOutcome(t *testing.T) {
	conn := testDB(t)
	seed(t, conn)
	ctx := context.Background()
	svc := localauth.Service{DB: conn, Now: func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }}

	// Successful login: identity resolves, record success with user_id.
	identity, err := svc.Login(ctx, tenantA, empA, goodPass)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	outcome := mapLoginError(err)
	if err := recordInTx(t, conn, authaudit.Event{TenantID: tenantA, UserID: identity.UserID, AttemptedEmployeeNo: empA, Outcome: outcome}); err != nil {
		t.Fatalf("record success: %v", err)
	}
	r := queryRow(t, conn, string(authaudit.OutcomeSuccess))
	if r.userID == nil || *r.userID != userA || r.employeeNo != empA {
		t.Fatalf("unexpected success row: %+v", r)
	}

	// Wrong password: localauth returns ErrInvalidCredentials without resolving a
	// user_id, so the attempt is recorded unresolved.
	_, err = svc.Login(ctx, tenantA, empA, "wrong-password")
	outcome = mapLoginError(err)
	if outcome != authaudit.OutcomeInvalidCredentials {
		t.Fatalf("expected invalid_credentials outcome, got %s", outcome)
	}
	if err := recordInTx(t, conn, authaudit.Event{TenantID: tenantA, UserID: "", AttemptedEmployeeNo: empA, Outcome: outcome}); err != nil {
		t.Fatalf("record failure: %v", err)
	}
	r = queryRow(t, conn, string(authaudit.OutcomeInvalidCredentials))
	if r.userID != nil || r.employeeNo != empA {
		t.Fatalf("unexpected failure row: %+v", r)
	}
}

// mapLoginError is the outcome mapping the login endpoint will own; it lives in
// the test here to prove the localauth→authaudit vocabulary lines up without
// coupling the authaudit package to any provider.
func mapLoginError(err error) authaudit.Outcome {
	switch {
	case err == nil:
		return authaudit.OutcomeSuccess
	case errors.Is(err, localauth.ErrInvalidCredentials):
		return authaudit.OutcomeInvalidCredentials
	case errors.Is(err, localauth.ErrAccountDisabled):
		return authaudit.OutcomeDisabled
	case errors.Is(err, localauth.ErrAccountLocked):
		return authaudit.OutcomeLocked
	case errors.Is(err, localauth.ErrCredentialUnavailable):
		return authaudit.OutcomeUnavailable
	default:
		return authaudit.OutcomeUnavailable
	}
}
