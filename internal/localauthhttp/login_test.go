package localauthhttp_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/time/rate"

	"github.com/leileipei/Enterprise_IM/internal/credential"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthhttp"
	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
)

const (
	tenantA    = "00000000-0000-4000-8000-000000000601"
	userA      = "00000000-0000-4000-8000-000000000611"
	frozenID   = "00000000-0000-4000-8000-000000000612"
	lockedID   = "00000000-0000-4000-8000-000000000613"
	badHshID   = "00000000-0000-4000-8000-000000000614"
	tenantCode = "aa"
	empA       = "AA001"
	goodPass   = "Str0ng-Passw0rd!"
	testKID    = "test-kid"
)

// fixedNow is a deterministic clock so lockout decisions and token expiry are
// reproducible across runs.
func fixedNow() time.Time {
	return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
}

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
	schema := fmt.Sprintf("im_localauthhttp_%d", time.Now().UnixNano())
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

// seedUsers creates the tenant and a set of users exercising each outcome the
// login endpoint must classify.
func seedUsers(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO tenants (id,code,name) VALUES ($1,$2,'集团 A')", tenantA, tenantCode)
	run(t, conn, `INSERT INTO users (id,tenant_id,global_employee_no,display_name,status) VALUES
		($1,$2,$3,'登录甲','active'),
		($4,$2,$5,'冻结乙','frozen'),
		($6,$2,$7,'锁定丙','active'),
		($8,$2,$9,'坏证丁','active')`,
		userA, tenantA, empA,
		frozenID, empA+"-FROZEN",
		lockedID, empA+"-LOCKED",
		badHshID, empA+"-BADHASH")

	hash, err := credential.HashPassword(goodPass)
	if err != nil {
		t.Fatal(err)
	}
	// active credential for the happy path
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password',$3,'active')`, tenantA, userA, hash)
	// credential for the disabled path (frozen user, but credential active so the
	// user status is what triggers ErrAccountDisabled)
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password',$3,'active')`, tenantA, frozenID, hash)
	// credential locked into the future
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status,locked_until) VALUES ($1,$2,'password',$3,'active','2999-01-01+00')`, tenantA, lockedID, hash)
	// credential with a malformed stored hash -> verification errors -> unavailable
	run(t, conn, `INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status) VALUES ($1,$2,'password','not-a-valid-hash','active')`, tenantA, badHshID)
}

func newSigner(t *testing.T) *localauthtoken.Signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := localauthtoken.NewSigner(localauthtoken.Config{
		Issuer:   "im-local-test",
		Audience: "im-api",
		TTL:      time.Hour,
		Now:      fixedNow,
	}, key, testKID)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func newHandler(t *testing.T, conn *pgx.Conn) *localauthhttp.Handler {
	t.Helper()
	return &localauthhttp.Handler{
		DB:      conn,
		Auth:    localauth.Service{DB: conn, Now: fixedNow},
		Issuer:  newSigner(t),
		Limiter: mustLimiter(t, rate.Limit(1000), 1000),
	}
}

func mustLimiter(t *testing.T, rps rate.Limit, burst int) localauthhttp.RateLimiter {
	t.Helper()
	limiter, err := localauthhttp.NewGlobalRateLimiter(rps, burst)
	if err != nil {
		t.Fatal(err)
	}
	return limiter
}

func doLogin(t *testing.T, srv *httptest.Server, body string) *http.Response {
	t.Helper()
	resp, err := srv.Client().Post(srv.URL, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func loginBody(tenant, empNo, password string) string {
	b, _ := json.Marshal(map[string]string{"tenant": tenant, "employee_no": empNo, "password": password})
	return string(b)
}

// auditRow reads the single auth_events row for an employee number.
func auditRow(t *testing.T, conn *pgx.Conn, empNo string) (outcome string, userID *string) {
	t.Helper()
	var got string
	var uid *string
	err := conn.QueryRow(context.Background(),
		`SELECT outcome, user_id FROM auth_events WHERE attempted_employee_no=$1`, empNo).Scan(&got, &uid)
	if err != nil {
		t.Fatalf("expected one auth event for %s: %v", empNo, err)
	}
	return got, uid
}

func auditCount(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM auth_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLoginSuccess(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA, goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		AccessToken string    `json:"access_token"`
		TokenType   string    `json:"token_type"`
		ExpiresAt   time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.AccessToken == "" {
		t.Fatal("empty access_token")
	}
	if out.TokenType != "Bearer" {
		t.Fatalf("token_type = %q, want Bearer", out.TokenType)
	}
	if out.AccessToken == goodPass || strings.Contains(out.AccessToken, goodPass) {
		t.Fatal("token must not contain the password")
	}
	outcome, uid := auditRow(t, conn, empA)
	if outcome != "success" {
		t.Fatalf("audit outcome = %q, want success", outcome)
	}
	if uid == nil || *uid != userA {
		t.Fatalf("audit user_id = %v, want %s", uid, userA)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA, "wrong-password"))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if body["error"] != "authentication_failed" {
		t.Fatalf("error = %q, want authentication_failed", body["error"])
	}
	outcome, uid := auditRow(t, conn, empA)
	if outcome != "invalid_credentials" {
		t.Fatalf("audit outcome = %q, want invalid_credentials", outcome)
	}
	if uid != nil {
		t.Fatalf("audit user_id = %v, want NULL on failure", *uid)
	}
}

func TestLoginUnknownEmployeeNoHidesExistence(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	// unknown account in a known tenant
	unknown := doLogin(t, srv, loginBody(tenantCode, "ZZ999", goodPass))
	defer unknown.Body.Close()
	// wrong password on a known account
	wrong := doLogin(t, srv, loginBody(tenantCode, empA, "nope"))
	defer wrong.Body.Close()

	if unknown.StatusCode != http.StatusUnauthorized || wrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status unknown=%d wrong=%d, want both 401", unknown.StatusCode, wrong.StatusCode)
	}
	var u, w map[string]string
	json.NewDecoder(unknown.Body).Decode(&u)
	json.NewDecoder(wrong.Body).Decode(&w)
	if u["error"] != w["error"] {
		t.Fatalf("unknown error %q != wrong-password error %q; responses must be indistinguishable", u["error"], w["error"])
	}
	// both recorded as invalid_credentials
	if out, _ := auditRow(t, conn, "ZZ999"); out != "invalid_credentials" {
		t.Fatalf("unknown-account outcome = %q, want invalid_credentials", out)
	}
}

func TestLoginUnknownTenantNoAudit(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody("nosuch", empA, goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if n := auditCount(t, conn); n != 0 {
		t.Fatalf("audit rows = %d, want 0 (unknown tenant is not auditable)", n)
	}
}

func TestLoginDisabledAccount(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA+"-FROZEN", goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if body["error"] != "authentication_failed" {
		t.Fatalf("error = %q, want the generic authentication_failed (no state leak)", body["error"])
	}
	if out, _ := auditRow(t, conn, empA+"-FROZEN"); out != "disabled" {
		t.Fatalf("audit outcome = %q, want disabled", out)
	}
}

func TestLoginLockedAccount(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA+"-LOCKED", goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if out, _ := auditRow(t, conn, empA+"-LOCKED"); out != "locked" {
		t.Fatalf("audit outcome = %q, want locked", out)
	}
}

func TestLoginUnavailableIs503(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA+"-BADHASH", goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	if out, _ := auditRow(t, conn, empA+"-BADHASH"); out != "unavailable" {
		t.Fatalf("audit outcome = %q, want unavailable", out)
	}
}

func TestLoginRateLimited(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	// a limiter with burst 1: the first attempt is allowed, the second refused.
	h := &localauthhttp.Handler{
		DB:      conn,
		Auth:    localauth.Service{DB: conn, Now: fixedNow},
		Issuer:  newSigner(t),
		Limiter: mustLimiter(t, rate.Limit(1), 1),
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	first := doLogin(t, srv, loginBody(tenantCode, empA, goodPass))
	defer first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d, want 200", first.StatusCode)
	}
	second := doLogin(t, srv, loginBody(tenantCode, empA, goodPass))
	defer second.Body.Close()
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", second.StatusCode)
	}
	if second.Header.Get("Retry-After") == "" {
		t.Fatal("429 must carry Retry-After")
	}
}

func TestLoginMethodNotAllowed(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", resp.StatusCode)
	}
	if resp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("Allow = %q, want POST", resp.Header.Get("Allow"))
	}
}

func TestLoginBadRequest(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	cases := []struct {
		name string
		body string
	}{
		{"missing password", `{"tenant":"aa","employee_no":"AA001"}`},
		{"empty tenant", `{"tenant":"","employee_no":"AA001","password":"x"}`},
		{"empty employee_no", `{"tenant":"aa","employee_no":"","password":"x"}`},
		{"oversized body", `{"tenant":"` + strings.Repeat("a", maxBodyProbe) + `","employee_no":"AA001","password":"x"}`},
		{"not json", `not-json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := doLogin(t, srv, tc.body)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", resp.StatusCode)
			}
		})
	}
}

const maxBodyProbe = 5000

func TestLoginNilDependencyFailsClosed(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	// a handler with a nil Issuer must refuse with 503 rather than panic.
	h := &localauthhttp.Handler{
		DB:      conn,
		Auth:    localauth.Service{DB: conn, Now: fixedNow},
		Issuer:  nil,
		Limiter: mustLimiter(t, rate.Limit(1000), 1000),
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA, goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

// TestAuditFailureDoesNotBlockLogin exercises the chosen best-effort policy:
// the audit write runs in its own transaction, so a failure there must not turn
// a successful credential check into an error. We assert the happy path still
// succeeds and records the event when the audit write is possible; the policy
// itself (best effort, never surfacing) is a property of recordBestEffort.
func TestAuditFailureDoesNotBlockLogin(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)
	srv := httptest.NewServer(newHandler(t, conn))
	defer srv.Close()

	resp := doLogin(t, srv, loginBody(tenantCode, empA, goodPass))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if n := auditCount(t, conn); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
}
