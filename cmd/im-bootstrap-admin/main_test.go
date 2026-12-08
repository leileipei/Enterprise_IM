package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func testEnv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

var testArgs = []string{
	"-tenant", "a",
	"-organization", "a",
	"-employee-no", "BOOT01",
	"-display-name", "引导管理员",
}

func openFailed(context.Context, string) (*pgx.Conn, error) {
	return nil, errors.New("dial tcp 127.0.0.1:1: connect: refused")
}

func TestConfigFromEnvRequiresExplicitEnablement(t *testing.T) {
	const databaseURL = "postgres://im@example.invalid:5432/im"
	for _, values := range []map[string]string{
		nil,
		{"IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "TRUE", "IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "True", "IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "1", "IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "yes", "IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": " true ", "IM_DATABASE_URL": databaseURL},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true"},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "  "},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "http://im@example.invalid:5432/im"},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "redis://im@example.invalid:6379"},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "postgres:///im"},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "://"},
		{"IM_BOOTSTRAP_ADMIN_ENABLED": "true", "IM_DATABASE_URL": "postgres://im:not a host/im"},
	} {
		if _, err := configFromEnv(testEnv(values)); err == nil {
			t.Fatalf("unsafe bootstrap config accepted: %+v", values)
		}
	}
	config, err := configFromEnv(testEnv(map[string]string{
		"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
		"IM_DATABASE_URL":            " postgres://im@example.invalid:5432/im ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if config.DatabaseURL != "postgres://im@example.invalid:5432/im" {
		t.Fatalf("database URL not trimmed: %q", config.DatabaseURL)
	}
}

func TestParseArgsRequiresAllFourFlags(t *testing.T) {
	// Each missing flag must be named, and named deterministically, so an
	// operator fixing one at a time is not sent in circles.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "-tenant is required"},
		{testArgs[2:], "-tenant is required"},
		{testArgs[4:], "-tenant is required"},
		{testArgs[6:], "-tenant is required"},
		{[]string{"-tenant", "a", "-employee-no", "BOOT01", "-display-name", "引导管理员"}, "-organization is required"},
		{[]string{"-tenant", "a", "-organization", "a", "-display-name", "引导管理员"}, "-employee-no is required"},
		{[]string{"-tenant", "a", "-organization", "a", "-employee-no", "BOOT01"}, "-display-name is required"},
		{[]string{"-tenant", "   ", "-organization", "a", "-employee-no", "BOOT01", "-display-name", "引导管理员"}, "-tenant is required"},
		{[]string{"-tenant", "a", "-organization", "a", "-employee-no", "BOOT01", "-display-name", "  "}, "-display-name is required"},
		{[]string{"-unknown", "x"}, "usage:"},
		{append(append([]string{}, testArgs...), "extra"), "usage:"},
	} {
		_, err := parseArgs(tc.args)
		if err == nil {
			t.Fatalf("unsafe arguments accepted: %v", tc.args)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("arguments %v: error %q does not mention %q", tc.args, err, tc.want)
		}
	}
	parsed, err := parseArgs(testArgs)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.TenantCode != "a" || parsed.OrganizationCode != "a" ||
		parsed.GlobalEmployeeNo != "BOOT01" || parsed.DisplayName != "引导管理员" {
		t.Fatalf("parsed arguments: %+v", parsed)
	}
}

func TestRunRefusesWithoutExplicitEnablement(t *testing.T) {
	var stdout, stderr strings.Builder
	called := false
	code := run(context.Background(), testArgs, &stdout, &stderr, testEnv(map[string]string{
		"IM_DATABASE_URL": "postgres://im@example.invalid:5432/im",
	}), func(context.Context, string) (*pgx.Conn, error) {
		called = true
		return nil, nil
	})
	if code != exitRefused {
		t.Fatalf("exit code: got %d want %d", code, exitRefused)
	}
	if called {
		t.Fatal("disabled command still opened the database")
	}
	if stdout.Len() != 0 {
		t.Fatalf("refused run wrote to stdout: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "IM_BOOTSTRAP_ADMIN_ENABLED") {
		t.Fatalf("stderr does not name the gate: %q", stderr.String())
	}
}

func TestRunRejectsMalformedArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-tenant", "a"}, "-organization is required"},
		{[]string{"-tenant"}, "usage:"},
		{[]string{"-unknown", "x"}, "usage:"},
	} {
		var stdout, stderr strings.Builder
		code := run(context.Background(), tc.args, &stdout, &stderr, testEnv(map[string]string{
			"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
			"IM_DATABASE_URL":            "postgres://im@example.invalid:5432/im",
		}), openFailed)
		if code != exitOperator {
			t.Fatalf("exit code for %v: got %d want %d", tc.args, code, exitOperator)
		}
		if !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("arguments %v: stderr %q does not mention %q", tc.args, stderr.String(), tc.want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("rejected run wrote to stdout: %q", stdout.String())
		}
	}
}

// TestRunNeverEchoesTheDatabaseURL guards the credential red line: failing to
// connect must not print the URL, which can carry a password.
func TestRunNeverEchoesTheDatabaseURL(t *testing.T) {
	const secretURL = "postgres://im:s3cr3t@example.invalid:5432/im"
	var stdout, stderr strings.Builder
	code := run(context.Background(), testArgs, &stdout, &stderr, testEnv(map[string]string{
		"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
		"IM_DATABASE_URL":            secretURL,
	}), openFailed)
	if code != exitRefused {
		t.Fatalf("exit code: got %d want %d", code, exitRefused)
	}
	if strings.Contains(stderr.String(), "s3cr3t") || strings.Contains(stderr.String(), "example.invalid") {
		t.Fatalf("database details leaked to stderr: %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("refused run wrote to stdout: %q", stdout.String())
	}
}

// bootstrapFixture provisions a private schema holding the tenant, legal entity,
// and organization the command needs, and hands back the pieces run() takes.
func bootstrapFixture(t *testing.T) (databaseURL string, open func(context.Context, string) (*pgx.Conn, error), tenantCode, organizationCode string) {
	t.Helper()
	dsn := os.Getenv("IM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set IM_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("im_boot_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(context.Background())
	})
	if _, err := admin.Exec(ctx, "SET search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../../db/migrations/000001_group_foundation.up.sql", "../../db/migrations/000002_admin_access.up.sql"} {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.PgConn().Exec(ctx, string(migration)).ReadAll(); err != nil {
			t.Fatal(err)
		}
	}
	// Every seeded row is fictional; the codes are what the command is invoked with.
	if _, err := admin.Exec(ctx, `
INSERT INTO tenants (id,code,name) VALUES ('00000000-0000-4000-8000-000000000301','im-bootstrap','引导测试集团');
INSERT INTO legal_entities (id,tenant_id,code,name) VALUES ('00000000-0000-4000-8000-000000000311','00000000-0000-4000-8000-000000000301','im-bootstrap','引导测试法人');
INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name)
VALUES ('00000000-0000-4000-8000-000000000321','00000000-0000-4000-8000-000000000301','00000000-0000-4000-8000-000000000311','company','im-bootstrap','引导测试公司')`); err != nil {
		t.Fatal(err)
	}
	// The opener is the injectable seam in run(): it opens the same DSN and then
	// scopes the session to the private schema. openConn itself is a one-line
	// pgx.Connect, and the DSN it would receive is asserted below.
	open = func(ctx context.Context, got string) (*pgx.Conn, error) {
		if got != dsn {
			t.Errorf("database URL not passed through unchanged")
			return nil, errors.New("database URL mismatch")
		}
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return nil, err
		}
		if _, err := conn.Exec(ctx, "SET search_path TO "+schema+", public"); err != nil {
			conn.Close(ctx)
			return nil, err
		}
		return conn, nil
	}
	return dsn, open, "im-bootstrap", "im-bootstrap"
}

// TestRunSuccessPathPrintsIdentifiersOnly drives the success path against a real
// PostgreSQL and pins what the operator sees: generated identifiers, and no
// name and no employee number.
func TestRunSuccessPathPrintsIdentifiersOnly(t *testing.T) {
	dsn, open, tenantCode, orgCode := bootstrapFixture(t)
	var stdout, stderr strings.Builder
	args := []string{"-tenant", tenantCode, "-organization", orgCode,
		"-employee-no", "BOOT01", "-display-name", "引导管理员"}
	code := run(context.Background(), args, &stdout, &stderr, testEnv(map[string]string{
		"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
		"IM_DATABASE_URL":            dsn,
	}), open)
	if code != exitOK {
		t.Fatalf("exit code: got %d want %d, stderr=%q", code, exitOK, stderr.String())
	}
	out := stdout.String()
	for _, key := range []string{"tenant_id=", "organization_id=", "user_id=", "membership_id=", "grant_id="} {
		if !strings.Contains(out, key) {
			t.Fatalf("stdout is missing %s: %q", key, out)
		}
	}
	if strings.Contains(out, "BOOT01") || strings.Contains(out, "引导管理员") ||
		strings.Contains(stderr.String(), "BOOT01") || strings.Contains(stderr.String(), "引导管理员") {
		t.Fatalf("personnel data reached the terminal: stdout=%q stderr=%q", out, stderr.String())
	}
	// Running twice is refused: the tenant now has an administrator.
	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), args, &stdout, &stderr, testEnv(map[string]string{
		"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
		"IM_DATABASE_URL":            dsn,
	}), open); code != exitRefused {
		t.Fatalf("second run exit code: got %d want %d", code, exitRefused)
	}
}

func TestRunRefusesUnknownTenantAndOrganization(t *testing.T) {
	dsn, open, tenantCode, _ := bootstrapFixture(t)
	for _, args := range [][]string{
		{"-tenant", "no-such-tenant", "-organization", tenantCode, "-employee-no", "BOOT09", "-display-name", "引导管理员"},
		{"-tenant", tenantCode, "-organization", "no-such-org", "-employee-no", "BOOT09", "-display-name", "引导管理员"},
	} {
		var stdout, stderr strings.Builder
		if code := run(context.Background(), args, &stdout, &stderr, testEnv(map[string]string{
			"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
			"IM_DATABASE_URL":            dsn,
		}), open); code != exitRefused {
			t.Fatalf("exit code for %v: got %d want %d", args, code, exitRefused)
		}
		if stdout.Len() != 0 {
			t.Fatalf("refused run wrote to stdout: %q", stdout.String())
		}
	}
}
