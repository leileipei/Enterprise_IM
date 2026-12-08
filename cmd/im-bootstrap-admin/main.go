// Command im-bootstrap-admin creates the first group administrator of a tenant.
//
// It exists to close the bootstrap gap: without it the first administrator of a
// fresh tenant could only be inserted by hand-written SQL. The command is a
// privileged local operation and is disabled unless IM_BOOTSTRAP_ADMIN_ENABLED is
// explicitly set to true (invariant 4). It runs exactly once per tenant: afterwards
// every administrator is granted through the management API.
//
// Output is deliberately limited to generated identifiers. Names and employee
// numbers are personnel data and must not reach the terminal history.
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

type bootstrapConfig struct {
	DatabaseURL string
}

type bootstrapArgs struct {
	TenantCode       string
	OrganizationCode string
	GlobalEmployeeNo string
	DisplayName      string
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

// parseArgs reads the four required flags. Unknown flags are rejected by flag.Parse.
func parseArgs(args []string) (bootstrapArgs, error) {
	fs := flag.NewFlagSet("im-bootstrap-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var parsed bootstrapArgs
	fs.StringVar(&parsed.TenantCode, "tenant", "", "existing tenant code")
	fs.StringVar(&parsed.OrganizationCode, "organization", "", "existing organization code within the tenant")
	fs.StringVar(&parsed.GlobalEmployeeNo, "employee-no", "", "global employee number for the new administrator")
	fs.StringVar(&parsed.DisplayName, "display-name", "", "display name for the new administrator")
	if err := fs.Parse(args); err != nil {
		return bootstrapArgs{}, errors.New("usage: im-bootstrap-admin -tenant <code> -organization <code> -employee-no <number> -display-name <name>")
	}
	if fs.NArg() != 0 {
		return bootstrapArgs{}, errors.New("usage: im-bootstrap-admin -tenant <code> -organization <code> -employee-no <number> -display-name <name>")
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
	conn, err := open(ctx, config.DatabaseURL)
	if err != nil {
		// Never echo the URL: it can carry credentials.
		fmt.Fprintln(stderr, "refused: cannot open the database")
		return exitRefused
	}
	defer conn.Close(ctx)

	result, err := access.Service{DB: conn}.BootstrapGroupAdmin(ctx, access.BootstrapAdminRequest{
		TenantCode:       parsed.TenantCode,
		OrganizationCode: parsed.OrganizationCode,
		GlobalEmployeeNo: parsed.GlobalEmployeeNo,
		DisplayName:      parsed.DisplayName,
	})
	switch {
	case errors.Is(err, access.ErrBootstrapAlreadyDone):
		fmt.Fprintln(stderr, "refused: this tenant already has an administrator; grant further administrators through the management API")
		return exitRefused
	case errors.Is(err, access.ErrNotFound):
		fmt.Fprintln(stderr, "refused: the tenant or organization does not exist")
		return exitRefused
	case errors.Is(err, access.ErrConflict):
		fmt.Fprintln(stderr, "refused: the tenant, organization, or its legal entity is not active")
		return exitRefused
	case errors.Is(err, access.ErrEmployeeNoTaken):
		fmt.Fprintln(stderr, "refused: that employee number is already used in this tenant")
		return exitRefused
	case errors.Is(err, access.ErrInvalidRequest):
		fmt.Fprintln(stderr, "refused: the supplied values are missing, over-long, or contain a NUL byte")
		return exitOperator
	case err != nil:
		// The database or audit layer failed; the transaction rolled back.
		fmt.Fprintln(stderr, "refused: the bootstrap did not complete and nothing was committed")
		return exitRefused
	}
	// Identifiers only: no names and no employee numbers on the terminal.
	fmt.Fprintf(stdout, "tenant_id=%s\norganization_id=%s\nuser_id=%s\nmembership_id=%s\ngrant_id=%s\n",
		result.TenantID, result.OrganizationID, result.UserID, result.MembershipID, result.GrantID)
	return exitOK
}

func commandMain() int {
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv, openConn)
}

func main() { os.Exit(commandMain()) }
