// Command im-bootstrap-admin creates the first group administrator of a tenant.
//
// It exists to close the bootstrap gap: without it the first administrator of a
// fresh tenant could only be inserted by hand-written SQL. The command is a
// privileged local operation and is disabled unless IM_BOOTSTRAP_ADMIN_ENABLED is
// explicitly set to true (invariant 4). It runs exactly once per tenant: afterwards
// every administrator is granted through the management API.
//
// It has two mutually exclusive modes, and which one runs is decided by whether
// -membership is given:
//
//   - Creation mode (default): -tenant -organization -employee-no -display-name.
//     Inserts a new user with a primary membership and elevates it. This is the
//     shape for a tenant with no people yet.
//   - Membership mode: -tenant -membership <user_organizations id>. Elevates an
//     employment that already exists. This is the shape for a tenant whose people
//     were created by import, where creation mode would duplicate an identity that
//     is already there. The two modes cannot be combined, because the flags
//     describe two different targets.
//
// Both modes are refused once the tenant holds any administrator grant.
//
// In creation mode the new administrator can be given an initial password in the
// same run by naming a file through IM_BOOTSTRAP_ADMIN_PASSWORD_FILE. Without it the
// account holds authority but cannot log in locally, which is the shape the command
// had before and remains the default. Membership mode rejects that variable: the
// target is an existing person who may already hold a working credential, and
// overwriting it is not something a bootstrap should do silently.
//
// Output is deliberately limited to generated identifiers. Names and employee
// numbers are personnel data and must not reach the terminal history, and neither
// does the password.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	exitOK       = 0
	exitRefused  = 1
	exitOperator = 2
)

// maxBootstrapPasswordFileBytes bounds how much of the password file is read, so
// a wrong path pointing at a large file cannot exhaust memory. Only the first line
// is used; anything past it is ignored.
const maxBootstrapPasswordFileBytes = 8192

type bootstrapConfig struct {
	DatabaseURL string
}

type bootstrapArgs struct {
	TenantCode       string
	OrganizationCode string
	GlobalEmployeeNo string
	DisplayName      string
	// MembershipID selects membership mode: elevate an existing employment
	// instead of creating a new user. Empty means creation mode.
	MembershipID string
}

// usesMembershipMode reports whether the arguments asked for membership mode. It
// is the single place that decides which mode runs, so the argument checks, the
// password rule, and the service call cannot disagree.
func (a bootstrapArgs) usesMembershipMode() bool {
	return strings.TrimSpace(a.MembershipID) != ""
}

// configFromEnv reads the fail-closed gate and the database location. Anything
// other than an explicit "true" keeps the command disabled.
func configFromEnv(getenv func(string) string) (bootstrapConfig, error) {
	if getenv("IM_BOOTSTRAP_ADMIN_ENABLED") != "true" {
		return bootstrapConfig{}, errors.New("IM_BOOTSTRAP_ADMIN_ENABLED must be exactly \"true\" to run this command")
	}
	databaseURL := strings.TrimSpace(getenv("IM_DATABASE_URL"))
	if databaseURL == "" {
		return bootstrapConfig{}, errors.New("IM_DATABASE_URL is required")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return bootstrapConfig{}, errors.New("IM_DATABASE_URL must be a postgres:// or postgresql:// URL with a host")
	}
	return bootstrapConfig{DatabaseURL: databaseURL}, nil
}

// parseArgs reads the flags. Unknown flags are rejected by flag.Parse. Without
// -membership the four creation-mode flags are required, in flag order; with it,
// only -tenant is required and the creation-mode flags must stay empty.
func parseArgs(args []string) (bootstrapArgs, error) {
	usage := errors.New("usage: im-bootstrap-admin -tenant <code> -organization <code> -employee-no <number> -display-name <name>" +
		"\n   or: im-bootstrap-admin -tenant <code> -membership <user_organizations id>")
	fs := flag.NewFlagSet("im-bootstrap-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var parsed bootstrapArgs
	fs.StringVar(&parsed.TenantCode, "tenant", "", "existing tenant code")
	fs.StringVar(&parsed.OrganizationCode, "organization", "", "existing organization code within the tenant")
	fs.StringVar(&parsed.GlobalEmployeeNo, "employee-no", "", "global employee number for the new administrator")
	fs.StringVar(&parsed.DisplayName, "display-name", "", "display name for the new administrator")
	fs.StringVar(&parsed.MembershipID, "membership", "", "existing user_organizations id to elevate instead of creating a new user")
	if err := fs.Parse(args); err != nil {
		return bootstrapArgs{}, usage
	}
	if fs.NArg() != 0 {
		return bootstrapArgs{}, usage
	}
	if parsed.usesMembershipMode() {
		if strings.TrimSpace(parsed.TenantCode) == "" {
			return bootstrapArgs{}, errors.New("-tenant is required")
		}
		// The two modes name different targets. Accepting both would leave the
		// operator guessing which one won.
		for _, conflicting := range []struct {
			name  string
			value string
		}{
			{"-organization", parsed.OrganizationCode},
			{"-employee-no", parsed.GlobalEmployeeNo},
			{"-display-name", parsed.DisplayName},
		} {
			if strings.TrimSpace(conflicting.value) != "" {
				return bootstrapArgs{}, fmt.Errorf("-membership cannot be combined with %s", conflicting.name)
			}
		}
		return parsed, nil
	}
	// Checked in flag order so the operator always sees the same first complaint.
	for _, required := range []struct {
		name  string
		value string
	}{
		{"-tenant", parsed.TenantCode},
		{"-organization", parsed.OrganizationCode},
		{"-employee-no", parsed.GlobalEmployeeNo},
		{"-display-name", parsed.DisplayName},
	} {
		if strings.TrimSpace(required.value) == "" {
			return bootstrapArgs{}, fmt.Errorf("%s is required", required.name)
		}
	}
	return parsed, nil
}

// initialPasswordFromEnv reads the optional initial password for the new
// administrator. The secret arrives through a file named by
// IM_BOOTSTRAP_ADMIN_PASSWORD_FILE, never through an argument: a command line is
// kept in shell history and visible to every other user on the host. The first
// line of the file is the password and only its line terminator is stripped, so
// leading and trailing spaces remain part of the secret.
//
// An unset or blank variable means no credential is seeded and the run keeps the
// original bootstrap shape. Every problem with the file is an operator error and
// is reported without echoing its contents or the path's neighbours.
func initialPasswordFromEnv(getenv func(string) string) (string, error) {
	path := strings.TrimSpace(getenv("IM_BOOTSTRAP_ADMIN_PASSWORD_FILE"))
	if path == "" {
		return "", nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("IM_BOOTSTRAP_ADMIN_PASSWORD_FILE points at a file that cannot be opened")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBootstrapPasswordFileBytes+1))
	if err != nil {
		return "", errors.New("IM_BOOTSTRAP_ADMIN_PASSWORD_FILE points at a file that cannot be read")
	}
	if len(data) > maxBootstrapPasswordFileBytes {
		return "", errors.New("IM_BOOTSTRAP_ADMIN_PASSWORD_FILE points at a file that is too large")
	}
	password := string(data)
	if index := strings.IndexByte(password, '\n'); index >= 0 {
		password = password[:index]
	}
	password = strings.TrimSuffix(password, "\r")
	if strings.TrimSpace(password) == "" {
		return "", errors.New("the file named by IM_BOOTSTRAP_ADMIN_PASSWORD_FILE holds no password")
	}
	return password, nil
}

// openConn is injectable so tests can supply a connection without a live server.
func openConn(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, databaseURL)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string,
	open func(context.Context, string) (*pgx.Conn, error)) int {
	config, err := configFromEnv(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "refused:", err)
		return exitRefused
	}
	parsed, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitOperator
	}
	// Membership mode targets a person who may already hold a working credential,
	// so seeding one is not an option this command takes. Refuse before touching
	// the database, so the run cannot half-start.
	if parsed.usesMembershipMode() && strings.TrimSpace(getenv("IM_BOOTSTRAP_ADMIN_PASSWORD_FILE")) != "" {
		fmt.Fprintln(stderr, "refused: -membership mode does not seed a password; the target is an existing person whose credential this command must not replace")
		return exitOperator
	}
	// Read the password before opening the database: bad input must not cost a
	// connection, and the run must not half-start.
	password, err := initialPasswordFromEnv(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "refused:", err)
		return exitOperator
	}
	conn, err := open(ctx, config.DatabaseURL)
	if err != nil {
		// Never echo the URL: it can carry credentials.
		fmt.Fprintln(stderr, "refused: cannot open the database")
		return exitRefused
	}
	defer conn.Close(ctx)

	var (
		tenantID       string
		organizationID string
		userID         string
		membershipID   string
		grantID        string
		credentialSet  bool
	)
	if parsed.usesMembershipMode() {
		elevated, err := access.Service{DB: conn}.BootstrapExistingGroupAdmin(ctx, access.BootstrapExistingAdminRequest{
			TenantCode:   parsed.TenantCode,
			MembershipID: parsed.MembershipID,
		})
		if err != nil {
			return reportRefusal(stderr, err, true)
		}
		tenantID, organizationID = elevated.TenantID, elevated.OrganizationID
		userID, membershipID, grantID = elevated.UserID, elevated.MembershipID, elevated.GrantID
	} else {
		result, err := access.Service{DB: conn}.BootstrapGroupAdmin(ctx, access.BootstrapAdminRequest{
			TenantCode:       parsed.TenantCode,
			OrganizationCode: parsed.OrganizationCode,
			GlobalEmployeeNo: parsed.GlobalEmployeeNo,
			DisplayName:      parsed.DisplayName,
			InitialPassword:  password,
		})
		if err != nil {
			return reportRefusal(stderr, err, false)
		}
		tenantID, organizationID = result.TenantID, result.OrganizationID
		userID, membershipID, grantID = result.UserID, result.MembershipID, result.GrantID
		credentialSet = result.CredentialSet
	}
	// Identifiers only: no names and no employee numbers on the terminal. The
	// six-line shape is fixed and shared by both modes.
	credentialState := "none"
	if credentialSet {
		credentialState = "seeded"
	}
	fmt.Fprintf(stdout, "tenant_id=%s\norganization_id=%s\nuser_id=%s\nmembership_id=%s\ngrant_id=%s\ninitial_credential=%s\n",
		tenantID, organizationID, userID, membershipID, grantID, credentialState)
	return exitOK
}

// reportRefusal maps a service error to an exit code and one line on stderr.
// membership selects the wording of the two cases whose subject differs between
// the modes: without -membership the target is an organization code, with it an
// existing employment. ErrEmployeeNoTaken and ErrPasswordTooShort cannot occur in
// membership mode; the cases stay because they are harmless and keep the mapping
// in one place.
func reportRefusal(stderr io.Writer, err error, membership bool) int {
	switch {
	case errors.Is(err, access.ErrBootstrapAlreadyDone):
		fmt.Fprintln(stderr, "refused: this tenant already has an administrator; grant further administrators through the management API")
		return exitRefused
	case errors.Is(err, access.ErrNotFound):
		if membership {
			fmt.Fprintln(stderr, "refused: the tenant or that employment does not exist")
		} else {
			fmt.Fprintln(stderr, "refused: the tenant or organization does not exist")
		}
		return exitRefused
	case errors.Is(err, access.ErrConflict):
		if membership {
			fmt.Fprintln(stderr, "refused: the tenant, the employment, the user, the organization, or its legal entity is not active, or the employment is outside its effective window")
		} else {
			fmt.Fprintln(stderr, "refused: the tenant, organization, or its legal entity is not active")
		}
		return exitRefused
	case errors.Is(err, access.ErrEmployeeNoTaken):
		fmt.Fprintln(stderr, "refused: that employee number is already used in this tenant")
		return exitRefused
	case errors.Is(err, access.ErrInvalidRequest):
		fmt.Fprintln(stderr, "refused: the supplied values are missing, over-long, or contain a NUL byte")
		return exitOperator
	case errors.Is(err, access.ErrPasswordTooShort):
		// Nothing about the secret is reported, not even its length.
		fmt.Fprintln(stderr, "refused: the initial password is too short")
		return exitOperator
	}
	// The database or audit layer failed; the transaction rolled back.
	fmt.Fprintln(stderr, "refused: the bootstrap did not complete and nothing was committed")
	return exitRefused
}

func commandMain() int {
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv, openConn)
}

func main() { os.Exit(commandMain()) }
