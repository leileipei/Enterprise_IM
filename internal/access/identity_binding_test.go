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
)

// Issuers named by the fake deployment's configuration. They are documentation
// hostnames; no request leaves this package.
const (
	idpIssuer = "https://idp.example.test/corp"
	idpOther  = "https://idp.example.test/other"
)

// Grant and fixture identifiers continue the numbering the credential tests
// leave off at ...211, so no two test files in this package share a value.
const (
	idGrantGroup  = "00000000-0000-4000-8000-000000000266"
	idGrantOrgA   = "00000000-0000-4000-8000-000000000267"
	idGrantOrgA2  = "00000000-0000-4000-8000-000000000268"
	idPersonD     = "00000000-0000-4000-8000-000000000269"
	idMembershipD = "00000000-0000-4000-8000-000000000270"
	idMissingUser = "00000000-0000-4000-8000-000000000271"
)

var (
	idSubjectLong  = strings.Repeat("s", access.MaxIdentitySubjectRunes)
	idSubjectOver  = strings.Repeat("s", access.MaxIdentitySubjectRunes+1)
	idIssuerLong   = strings.Repeat("i", access.MaxIdentityIssuerRunes+1)
	idSubjectBound = "subj-bound"
)

// applyIdentityMigration brings external_identities into the test schema. The
// shared harness applies a fixed migration subset that stops before 000004, so
// the table is applied here rather than widening the harness for one package.
func applyIdentityMigration(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	migration, err := os.ReadFile("../../db/migrations/000004_external_identities.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.PgConn().Exec(context.Background(), string(migration)).ReadAll(); err != nil {
		t.Fatal(err)
	}
}

// identityService builds a service that trusts exactly the issuers named in the
// call; passing none leaves the deployment without a provider, which is the
// closed state.
func identityService(conn *pgx.Conn, issuers ...string) access.Service {
	return access.Service{
		DB:              conn,
		Now:             func() time.Time { return fixedTime },
		IdentityIssuers: issuers,
	}
}

func seedIdentityGrant(t *testing.T, conn *pgx.Conn, grantID, role, scope string) {
	t.Helper()
	if role == "group_admin" {
		run(t, conn, "INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from) VALUES ($1,$2,$3,$4,'group_admin','2020-01-01')", grantID, tenantA, adminM, orgA)
		return
	}
	run(t, conn, "INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,effective_from) VALUES ($1,$2,$3,$4,'organization_admin',$5,'2020-01-01')", grantID, tenantA, adminM, orgA, scope)
}

// seedIdentityOutsider adds a tenant-A user who belongs only to orgA2, the
// organization an orgA-scoped administrator cannot reach.
func seedIdentityOutsider(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, "INSERT INTO users (id,tenant_id,global_employee_no,display_name) VALUES ($1,$2,'A009','越界目标')", idPersonD, tenantA)
	run(t, conn, "INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary) VALUES ($1,$2,$3,$4,'2020-01-01',true)", idMembershipD, tenantA, idPersonD, orgA2)
}

func identityAuditCount(t *testing.T, conn *pgx.Conn, action, outcome, reason string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action=$2 AND outcome=$3 AND ($4='' OR reason=$4)",
		tenantA, action, outcome, reason).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func identityRowCount(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM external_identities").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func identityStatus(t *testing.T, conn *pgx.Conn, userID, issuer, subject string) string {
	t.Helper()
	var status string
	err := conn.QueryRow(context.Background(),
		"SELECT status FROM external_identities WHERE tenant_id=$1 AND user_id=$2 AND issuer=$3 AND subject=$4",
		tenantA, userID, issuer, subject).Scan(&status)
	if err != nil {
		t.Fatalf("load binding %s at %s: %v", subject, issuer, err)
	}
	return status
}

func bindIdentity(t *testing.T, svc access.Service, userID, issuer, subject string) error {
	t.Helper()
	return svc.BindExternalIdentity(context.Background(), identity(),
		access.BindExternalIdentityRequest{UserID: userID, Issuer: issuer, Subject: subject})
}

func TestBindExternalIdentityRequiresConfiguredIssuer(t *testing.T) {
	cases := []struct {
		name    string
		issuers []string
	}{
		{"no provider named", nil},
		{"provider not trusted", []string{idpOther}},
	}
	for _, tc := range cases {
		conn := testDB(t)
		seedAccess(t, conn)
		applyIdentityMigration(t, conn)
		seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
		svc := identityService(conn, tc.issuers...)

		err := bindIdentity(t, svc, personA, idpIssuer, "subj-1")
		if !errors.Is(err, access.ErrInvalidRequest) {
			t.Errorf("%s: expected ErrInvalidRequest, got %v", tc.name, err)
		}
		// The refusal is a trust decision, so it is audited rather than rejected
		// silently in front of the transaction.
		if n := identityAuditCount(t, conn, "identity_bind", "deny", "issuer_not_allowed"); n != 1 {
			t.Errorf("%s: issuer_not_allowed deny count=%d want 1", tc.name, n)
		}
		if n := identityRowCount(t, conn); n != 0 {
			t.Errorf("%s: refused bind stored %d rows, want 0", tc.name, n)
		}
	}
}

func TestBindExternalIdentityHappyPath(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-1"); status != "active" {
		t.Fatalf("binding status=%s want active", status)
	}
	var tenantID, createdAt string
	err := conn.QueryRow(context.Background(),
		"SELECT tenant_id::text, created_at::text FROM external_identities WHERE issuer=$1 AND subject=$2", idpIssuer, "subj-1").
		Scan(&tenantID, &createdAt)
	if err != nil {
		t.Fatal(err)
	}
	if tenantID != tenantA {
		t.Fatalf("binding landed in tenant %s want %s", tenantID, tenantA)
	}
	// created_at is the column default now(), not the injected clock; asserting it
	// equals fixedTime would be asserting a fact this code never claims.
	if createdAt == "" {
		t.Fatal("binding has no created_at")
	}
	if n := identityAuditCount(t, conn, "identity_bind", "allow", "scope_granted"); n != 1 {
		t.Fatalf("identity_bind allow audit count=%d want 1", n)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", ""); n != 0 {
		t.Fatalf("identity_bind deny audit count=%d want 0", n)
	}
}

func TestBindExternalIdentityConflicts(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, adminA, idpIssuer, idSubjectBound); err != nil {
		t.Fatalf("seed bind: %v", err)
	}

	cases := []struct {
		name    string
		userID  string
		subject string
		want    error
		reason  string
	}{
		{"pair taken by another user", personA, idSubjectBound, access.ErrIdentitySubjectTaken, "subject_taken"},
		{"user already at this issuer", adminA, "subj-2", access.ErrConflict, "user_issuer_bound"},
		{"same pair again", adminA, idSubjectBound, access.ErrConflict, "binding_exists"},
	}
	for _, tc := range cases {
		err := bindIdentity(t, svc, tc.userID, idpIssuer, tc.subject)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: expected %v, got %v", tc.name, tc.want, err)
		}
		if n := identityAuditCount(t, conn, "identity_bind", "deny", tc.reason); n != 1 {
			t.Errorf("%s: %s deny count=%d want 1", tc.name, tc.reason, n)
		}
	}
	// Every conflict was a refusal recorded once, so nothing else was written.
	if n := identityRowCount(t, conn); n != 1 {
		t.Fatalf("conflicting binds stored %d rows, want 1", n)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "allow", ""); n != 1 {
		t.Fatalf("identity_bind allow audit count=%d want 1", n)
	}
}

func TestBindExternalIdentityRefusesDisabledBinding(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	// A user who was taken off a provider stays off it: the per-user-per-issuer
	// unique index still covers a disabled row, so binding a different account at
	// the same provider is a conflict rather than a route around the disable.
	run(t, conn, "INSERT INTO external_identities (issuer,subject,tenant_id,user_id,status) VALUES ($1,$2,$3,$4,'disabled')", idpIssuer, "subj-off", tenantA, personA)

	err := bindIdentity(t, svc, personA, idpIssuer, "subj-new")
	if !errors.Is(err, access.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-off"); status != "disabled" {
		t.Fatalf("refused rebind changed status to %s", status)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "binding_disabled"); n != 1 {
		t.Fatalf("binding_disabled deny count=%d want 1", n)
	}

	// Re-sending the very pair that is disabled is reported as already existing,
	// because that is what it is; re-enabling is EnableExternalIdentity's job.
	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-off"); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("expected ErrConflict for the disabled pair, got %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "binding_exists"); n != 1 {
		t.Fatalf("binding_exists deny count=%d want 1", n)
	}
	if n := identityRowCount(t, conn); n != 1 {
		t.Fatalf("refused binds stored %d rows, want 1", n)
	}
}

func TestBindExternalIdentityTargetBoundaries(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	cases := []struct {
		name   string
		userID string
	}{
		{"user does not exist", idMissingUser},
		{"user in another tenant", personB},
	}
	for _, tc := range cases {
		if err := bindIdentity(t, svc, tc.userID, idpIssuer, "subj-"+tc.name); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("%s: expected ErrNotFound, got %v", tc.name, err)
		}
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "not_visible"); n != 2 {
		t.Fatalf("not_visible deny count=%d want 2", n)
	}
	if n := identityRowCount(t, conn); n != 0 {
		t.Fatalf("boundary cases stored %d rows, want 0", n)
	}
}

func TestBindExternalIdentityFrozenTargetDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	run(t, conn, "UPDATE users SET status='frozen' WHERE id=$1", personA)
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-1"); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("frozen target allowed: %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "not_active"); n != 1 {
		t.Fatalf("not_active deny count=%d want 1", n)
	}
	if n := identityRowCount(t, conn); n != 0 {
		t.Fatalf("frozen target stored %d rows, want 0", n)
	}
}

func TestBindExternalIdentityWithoutGrantsDenied(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-1"); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("ungranted administrator allowed to bind: %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "not_visible"); n != 1 {
		t.Fatalf("not_visible deny count=%d want 1", n)
	}
	if n := identityRowCount(t, conn); n != 0 {
		t.Fatalf("ungranted bind stored %d rows, want 0", n)
	}
}

func TestBindExternalIdentityOrganizationScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityOutsider(t, conn)
	seedIdentityGrant(t, conn, idGrantOrgA, "organization_admin", orgA)
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, idPersonD, idpIssuer, "subj-1"); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope bind allowed: %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "deny", "not_visible"); n != 1 {
		t.Fatalf("out-of-scope deny count=%d want 1", n)
	}

	// The same administrator, once granted the organization the user actually
	// belongs to, may bind them.
	seedIdentityGrant(t, conn, idGrantOrgA2, "organization_admin", orgA2)
	if err := bindIdentity(t, svc, idPersonD, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("in-scope bind: %v", err)
	}
	if status := identityStatus(t, conn, idPersonD, idpIssuer, "subj-1"); status != "active" {
		t.Fatalf("binding status=%s want active", status)
	}
	if n := identityAuditCount(t, conn, "identity_bind", "allow", ""); n != 1 {
		t.Fatalf("identity_bind allow count=%d want 1", n)
	}
}

func TestExternalIdentityStatusTransitions(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := svc.DisableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-1"); status != "disabled" {
		t.Fatalf("status=%s want disabled", status)
	}
	if n := identityAuditCount(t, conn, "identity_disable", "allow", ""); n != 1 {
		t.Fatalf("identity_disable allow count=%d want 1", n)
	}
	if err := svc.DisableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("expected ErrConflict on second disable, got %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_disable", "deny", "binding_not_disabled"); n != 1 {
		t.Fatalf("binding_not_disabled deny count=%d want 1", n)
	}

	if err := svc.EnableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-1"); status != "active" {
		t.Fatalf("status=%s want active", status)
	}
	if n := identityAuditCount(t, conn, "identity_enable", "allow", ""); n != 1 {
		t.Fatalf("identity_enable allow count=%d want 1", n)
	}
	if err := svc.EnableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("expected ErrConflict on second enable, got %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_enable", "deny", "binding_not_active"); n != 1 {
		t.Fatalf("binding_not_active deny count=%d want 1", n)
	}

	if err := svc.DisableExternalIdentity(context.Background(), identity(), personA, idpOther, "subj-1"); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for absent binding, got %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_disable", "deny", "binding_absent"); n != 1 {
		t.Fatalf("binding_absent deny count=%d want 1", n)
	}
}

func TestExternalIdentityStatusTransitionsIgnoreIssuerAllowlist(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")

	if err := bindIdentity(t, identityService(conn, idpIssuer), personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("bind: %v", err)
	}

	// The deployment stopped trusting the provider. Taking the binding down must
	// still work, or an operator could never revoke access after the fact.
	stale := identityService(conn, idpOther)
	if err := stale.DisableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("disable under stale allowlist: %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-1"); status != "disabled" {
		t.Fatalf("status=%s want disabled", status)
	}
	if err := stale.EnableExternalIdentity(context.Background(), identity(), personA, idpIssuer, "subj-1"); err != nil {
		t.Fatalf("enable under stale allowlist: %v", err)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, "subj-1"); status != "active" {
		t.Fatalf("status=%s want active", status)
	}
}

func TestListExternalIdentities(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer, idpOther)

	if err := bindIdentity(t, svc, personA, idpIssuer, "subj-b"); err != nil {
		t.Fatalf("bind corp: %v", err)
	}
	if err := bindIdentity(t, svc, personA, idpOther, "subj-a"); err != nil {
		t.Fatalf("bind other: %v", err)
	}
	if err := svc.DisableExternalIdentity(context.Background(), identity(), personA, idpOther, "subj-a"); err != nil {
		t.Fatalf("disable: %v", err)
	}

	identities, err := svc.ListExternalIdentities(context.Background(), identity(), personA)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(identities) != 2 {
		t.Fatalf("list returned %d bindings want 2", len(identities))
	}
	// Ordered by issuer then subject, so "other" before "corp" would mean the
	// ordering silently changed.
	if identities[0].Issuer != idpIssuer || identities[0].Status != "active" || identities[0].Subject != "subj-b" {
		t.Errorf("first binding=%+v want %s/subj-b active", identities[0], idpIssuer)
	}
	if identities[1].Issuer != idpOther || identities[1].Status != "disabled" || identities[1].Subject != "subj-a" {
		t.Errorf("second binding=%+v want %s/subj-a disabled", identities[1], idpOther)
	}

	empty, err := svc.ListExternalIdentities(context.Background(), identity(), adminA)
	if err != nil {
		t.Fatalf("list unbound user: %v", err)
	}
	if empty == nil {
		t.Error("list of an unbound user returned nil, want an empty slice")
	}
	if len(empty) != 0 {
		t.Errorf("list of an unbound user returned %d bindings want 0", len(empty))
	}

	cases := []struct {
		name   string
		userID string
	}{
		{"user does not exist", idMissingUser},
		{"user in another tenant", personB},
	}
	for _, tc := range cases {
		if _, err := svc.ListExternalIdentities(context.Background(), identity(), tc.userID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("%s: expected ErrNotFound, got %v", tc.name, err)
		}
	}
	if n := identityAuditCount(t, conn, "identity_list", "deny", "not_visible"); n != 2 {
		t.Errorf("not_visible deny count=%d want 2", n)
	}

	// A frozen user's bindings stay readable: that is how an operator works out
	// why the login fails.
	run(t, conn, "UPDATE users SET status='frozen' WHERE id=$1", personA)
	frozen, err := svc.ListExternalIdentities(context.Background(), identity(), personA)
	if err != nil {
		t.Fatalf("list frozen user: %v", err)
	}
	if len(frozen) != 2 {
		t.Errorf("frozen user listed %d bindings want 2", len(frozen))
	}

	if n := identityAuditCount(t, conn, "identity_list", "allow", ""); n != 3 {
		t.Fatalf("identity_list allow count=%d want 3", n)
	}
}

func TestListExternalIdentitiesOrganizationScope(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityOutsider(t, conn)
	seedIdentityGrant(t, conn, idGrantOrgA, "organization_admin", orgA)
	svc := identityService(conn, idpIssuer)

	if _, err := svc.ListExternalIdentities(context.Background(), identity(), idPersonD); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("out-of-scope list allowed: %v", err)
	}
	if n := identityAuditCount(t, conn, "identity_list", "deny", "not_visible"); n != 1 {
		t.Fatalf("out-of-scope deny count=%d want 1", n)
	}
}

func TestBindExternalIdentityAuditFailureRollsBack(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	run(t, conn, "ALTER TABLE audit_events ADD CONSTRAINT reject_identity_bind CHECK (action <> 'identity_bind') NOT VALID")
	svc := identityService(conn, idpIssuer)

	err := bindIdentity(t, svc, personA, idpIssuer, "subj-1")
	if !errors.Is(err, access.ErrAuditUnavailable) {
		t.Fatalf("expected ErrAuditUnavailable, got %v", err)
	}
	if n := identityRowCount(t, conn); n != 0 {
		t.Fatalf("binding survived an audit failure: %d rows", n)
	}
}

func TestBindExternalIdentityInputShape(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyIdentityMigration(t, conn)
	seedIdentityGrant(t, conn, idGrantGroup, "group_admin", "")
	svc := identityService(conn, idpIssuer)

	rejected := []struct {
		name    string
		issuer  string
		subject string
	}{
		{"blank issuer", "   ", "subj-1"},
		{"blank subject", idpIssuer, "   "},
		{"missing user", "", "subj-1"},
		{"over-long issuer", idIssuerLong, "subj-1"},
		{"over-long subject", idpIssuer, idSubjectOver},
		{"NUL in subject", idpIssuer, "subj\x001"},
		// An embedded control character cannot be trimmed away, so it must be
		// refused; a trailing one is whitespace and simply trims.
		{"control character inside issuer", idpIssuer + "/\tx", "subj-1"},
	}
	for _, tc := range rejected {
		err := bindIdentity(t, svc, personA, tc.issuer, tc.subject)
		if !errors.Is(err, access.ErrInvalidRequest) {
			t.Errorf("%s: expected ErrInvalidRequest, got %v", tc.name, err)
		}
	}
	// Shape is decided before the transaction opens, so no audit row may appear.
	if n := identityAuditCount(t, conn, "identity_bind", "", ""); n != 0 {
		t.Errorf("malformed requests produced %d audits, want 0", n)
	}
	if n := identityRowCount(t, conn); n != 0 {
		t.Errorf("malformed requests stored %d rows, want 0", n)
	}

	// The ceiling is exclusive above it: exactly the maximum is accepted. Padding
	// is trimmed on both fields, so what is stored is what a caller has to send
	// back to disable the binding. The two binds go to different users because one
	// user may hold only one account per issuer.
	if err := bindIdentity(t, svc, personA, idpIssuer+"  ", idSubjectLong); err != nil {
		t.Errorf("subject at the ceiling rejected: %v", err)
	}
	if err := bindIdentity(t, svc, adminA, idpIssuer, "  subj-pad  "); err != nil {
		t.Errorf("padded subject rejected: %v", err)
	}
	if n := identityRowCount(t, conn); n != 2 {
		t.Fatalf("valid binds stored %d rows, want 2", n)
	}
	if status := identityStatus(t, conn, personA, idpIssuer, idSubjectLong); status != "active" {
		t.Errorf("ceiling subject status=%s want active", status)
	}
	if status := identityStatus(t, conn, adminA, idpIssuer, "subj-pad"); status != "active" {
		t.Errorf("padded subject was not stored trimmed: %s", status)
	}
}
