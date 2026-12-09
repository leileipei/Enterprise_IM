// Tests for membership mode: elevating an employment that already exists.
//
// The creation-mode fixtures in main_test.go cover the "tenant with no people yet"
// shape. These cover the other one: a tenant whose people were created by import,
// where the target is an existing user_organizations row and creation mode would
// duplicate an identity that is already there.
package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// membershipArgument is the fixture employment every test below elevates. The id is
// fictional and only meaningful inside the private schema bootstrapFixture creates.
const membershipArgument = "00000000-0000-4000-8000-000000000401"

func TestParseArgsMembershipModeRules(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		args        []string
		wantErr     string
		wantError   bool
		wantMembers bool
		wantTenant  string
	}{
		{
			name:      "membership without a tenant",
			args:      []string{"-membership", membershipArgument},
			wantError: true, wantErr: "-tenant is required",
		},
		{
			// A blank -membership is not membership mode. It falls back to
			// creation mode and complains about the first creation flag, so the
			// operator is never told a mode they did not ask for.
			name:      "blank membership falls back to creation mode",
			args:      []string{"-tenant", "a", "-membership", "   "},
			wantError: true, wantErr: "-organization is required",
		},
		{
			name:      "tab-only membership falls back to creation mode",
			args:      []string{"-tenant", "a", "-membership", "\t "},
			wantError: true, wantErr: "-organization is required",
		},
		{
			name:      "combined with organization",
			args:      []string{"-tenant", "a", "-membership", membershipArgument, "-organization", "a"},
			wantError: true, wantErr: "-membership cannot be combined with -organization",
		},
		{
			name:      "combined with employee-no",
			args:      []string{"-tenant", "a", "-membership", membershipArgument, "-employee-no", "BOOT01"},
			wantError: true, wantErr: "-membership cannot be combined with -employee-no",
		},
		{
			name:      "combined with display-name",
			args:      []string{"-tenant", "a", "-membership", membershipArgument, "-display-name", "引导管理员"},
			wantError: true, wantErr: "-membership cannot be combined with -display-name",
		},
		{
			name:        "complete membership request",
			args:        []string{"-tenant", "local-im", "-membership", membershipArgument},
			wantMembers: true, wantTenant: "local-im",
		},
		{
			// The service trims the id, so the flag accepts surrounding
			// whitespace instead of quietly elevating nothing.
			name:        "padded membership id is still membership mode",
			args:        []string{"-tenant", "local-im", "-membership", " " + membershipArgument + " "},
			wantMembers: true, wantTenant: "local-im",
		},
		{
			name:       "creation mode is unaffected",
			args:       []string{"-tenant", "a", "-organization", "a", "-employee-no", "BOOT01", "-display-name", "引导管理员"},
			wantTenant: "a",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			parsed, err := parseArgs(testCase.args)
			if testCase.wantError {
				if err == nil {
					t.Fatalf("expected an error, got %+v", parsed)
				}
				if !strings.Contains(err.Error(), testCase.wantErr) {
					t.Fatalf("error: got %q want it to contain %q", err, testCase.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if parsed.usesMembershipMode() != testCase.wantMembers {
				t.Fatalf("membership mode: got %v want %v for %v", parsed.usesMembershipMode(), testCase.wantMembers, testCase.args)
			}
			if parsed.TenantCode != testCase.wantTenant {
				t.Fatalf("tenant: got %q want %q", parsed.TenantCode, testCase.wantTenant)
			}
		})
	}
}

// TestRunMembershipModeRefusesBeforeOpeningDatabase pins the two refusals that must
// happen before any connection is made, so a refused run cannot half-start.
func TestRunMembershipModeRefusesBeforeOpeningDatabase(t *testing.T) {
	var called bool
	countOpen := func(context.Context, string) (*pgx.Conn, error) {
		called = true
		return openFailed(context.Background(), "unused")
	}
	args := []string{"-tenant", "local-im", "-membership", membershipArgument}

	t.Run("gate stays closed", func(t *testing.T) {
		var stdout, stderr strings.Builder
		called = false
		code := run(context.Background(), args, &stdout, &stderr, testEnv(map[string]string{
			"IM_DATABASE_URL": "postgres://im@example.invalid:5432/im",
		}), countOpen)
		if code != exitRefused {
			t.Fatalf("exit code: got %d want %d", code, exitRefused)
		}
		if called {
			t.Fatal("a gated run opened the database")
		}
		if !strings.Contains(stderr.String(), "IM_BOOTSTRAP_ADMIN_ENABLED") {
			t.Fatalf("stderr: %q", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("gated run wrote to stdout: %q", stdout.String())
		}
	})

	t.Run("password file is refused", func(t *testing.T) {
		var stdout, stderr strings.Builder
		called = false
		code := run(context.Background(), args, &stdout, &stderr, testEnv(map[string]string{
			"IM_BOOTSTRAP_ADMIN_ENABLED":       "true",
			"IM_DATABASE_URL":                  "postgres://im@example.invalid:5432/im",
			"IM_BOOTSTRAP_ADMIN_PASSWORD_FILE": writePasswordFile(t, "throwaway-fixture-password"),
		}), countOpen)
		if code != exitOperator {
			t.Fatalf("exit code: got %d want %d", code, exitOperator)
		}
		if called {
			t.Fatal("a refused membership run opened the database")
		}
		if !strings.Contains(stderr.String(), "-membership mode does not seed a password") {
			t.Fatalf("stderr: %q", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("refused run wrote to stdout: %q", stdout.String())
		}
	})
}

// membershipFixture adds the two rows membership mode needs on top of
// bootstrapFixture: an imported person and their primary employment.
func membershipFixture(t *testing.T, open func(context.Context, string) (*pgx.Conn, error), dsn string) (membershipID, userID string) {
	t.Helper()
	ctx := context.Background()
	conn, err := open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `
INSERT INTO users (id,tenant_id,global_employee_no,display_name)
VALUES ('00000000-0000-4000-8000-000000000411','00000000-0000-4000-8000-000000000301','IM-IMPORT-01','导入人员（合成测试）');
INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary)
VALUES ('00000000-0000-4000-8000-000000000401','00000000-0000-4000-8000-000000000301','00000000-0000-4000-8000-000000000411','00000000-0000-4000-8000-000000000321',now()-interval '1 day',true)`); err != nil {
		t.Fatal(err)
	}
	return membershipArgument, "00000000-0000-4000-8000-000000000411"
}

func membershipGrantCount(t *testing.T, open func(context.Context, string) (*pgx.Conn, error), dsn string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM admin_grants").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestRunMembershipModeSuccessPrintsIdentifiersOnly is the production case the
// whole increment exists for: a person who already exists becomes the tenant's
// first administrator, and the terminal only learns identifiers.
func TestRunMembershipModeSuccessPrintsIdentifiersOnly(t *testing.T) {
	dsn, open, tenantCode, _ := bootstrapFixture(t)
	membershipID, userID := membershipFixture(t, open, dsn)
	var stdout, stderr strings.Builder
	code := run(context.Background(), []string{"-tenant", tenantCode, "-membership", membershipID},
		&stdout, &stderr, testEnv(map[string]string{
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
	// The elevated employment and person are the ones that already existed: no new
	// identity was created for them.
	if got := valueAfter(t, out, "user_id="); got != userID {
		t.Fatalf("user_id: got %s want the existing %s", got, userID)
	}
	if got := valueAfter(t, out, "membership_id="); got != membershipID {
		t.Fatalf("membership_id: got %s want the existing %s", got, membershipID)
	}
	if got := valueAfter(t, out, "organization_id="); got != "00000000-0000-4000-8000-000000000321" {
		t.Fatalf("organization_id: got %s", got)
	}
	// No credential is seeded, so the operator is told that plainly instead of
	// being left to guess whether the target can log in.
	if got := valueAfter(t, out, "initial_credential="); got != "none" {
		t.Fatalf("initial_credential: got %q want none", got)
	}
	if strings.Contains(out, "IM-IMPORT-01") || strings.Contains(out, "导入人员") ||
		strings.Contains(stderr.String(), "IM-IMPORT-01") || strings.Contains(stderr.String(), "导入人员") {
		t.Fatalf("personnel data reached the terminal: stdout=%q stderr=%q", out, stderr.String())
	}
	// One grant, and running again is refused.
	if got := membershipGrantCount(t, open, dsn); got != 1 {
		t.Fatalf("admin_grants rows: got %d want 1", got)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"-tenant", tenantCode, "-membership", membershipID},
		&stdout, &stderr, testEnv(map[string]string{
			"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
			"IM_DATABASE_URL":            dsn,
		}), open); code != exitRefused {
		t.Fatalf("second run exit code: got %d want %d", code, exitRefused)
	}
}

// TestRunMembershipModeRefusalWording pins the operator-facing wording of the two
// refusals whose subject differs between the modes, and that a refused run commits
// nothing.
func TestRunMembershipModeRefusalWording(t *testing.T) {
	dsn, open, tenantCode, _ := bootstrapFixture(t)
	membershipFixture(t, open, dsn)
	env := testEnv(map[string]string{
		"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
		"IM_DATABASE_URL":            dsn,
	})
	for _, testCase := range []struct {
		name   string
		args   []string
		want   string
		retire bool
	}{
		{
			name: "unknown membership",
			args: []string{"-tenant", tenantCode, "-membership", "00000000-0000-4000-8000-000000000499"},
			want: "the tenant or that employment does not exist",
		},
		{
			// An ended employment is still a row, so this is a conflict and not a
			// miss: the target exists but may not hold authority today.
			name:   "ended membership",
			args:   []string{"-tenant", tenantCode, "-membership", membershipArgument},
			want:   "is not active, or the employment is outside its effective window",
			retire: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.retire {
				conn, err := open(context.Background(), dsn)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(context.Background(), "UPDATE user_organizations SET status='ended', effective_to=now() WHERE id=$1", membershipArgument); err != nil {
					t.Fatal(err)
				}
				conn.Close(context.Background())
			}
			var stdout, stderr strings.Builder
			if code := run(context.Background(), testCase.args, &stdout, &stderr, env, open); code != exitRefused {
				t.Fatalf("exit code: got %d want %d", code, exitRefused)
			}
			if !strings.Contains(stderr.String(), testCase.want) {
				t.Fatalf("stderr: got %q want it to contain %q", stderr.String(), testCase.want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("refused run wrote to stdout: %q", stdout.String())
			}
			if got := membershipGrantCount(t, open, dsn); got != 0 {
				t.Fatalf("admin_grants rows after a refusal: got %d want 0", got)
			}
		})
	}
}

// TestRunMembershipModeLetsTheDatabaseRejectAMalformedId keeps the validation
// boundary honest: the command does not parse the id, so a malformed one must
// surface as a database failure and not as a client-side verdict.
func TestRunMembershipModeLetsTheDatabaseRejectAMalformedId(t *testing.T) {
	dsn, open, tenantCode, _ := bootstrapFixture(t)
	var stdout, stderr strings.Builder
	code := run(context.Background(), []string{"-tenant", tenantCode, "-membership", "not-a-uuid"},
		&stdout, &stderr, testEnv(map[string]string{
			"IM_BOOTSTRAP_ADMIN_ENABLED": "true",
			"IM_DATABASE_URL":            dsn,
		}), open)
	if code == exitOK {
		t.Fatalf("a malformed id was accepted: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "refused:") {
		t.Fatalf("stderr: %q", stderr.String())
	}
	if got := membershipGrantCount(t, open, dsn); got != 0 {
		t.Fatalf("admin_grants rows: got %d want 0", got)
	}
}
