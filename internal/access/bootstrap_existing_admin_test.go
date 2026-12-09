package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	// existVirtualM names the employment whose insertion the database must
	// refuse: a virtual group cannot host members.
	existVirtualM = "00000000-0000-4000-8000-000000000272"
	// existLegalOffM elevates an employment inside a company whose legal entity
	// has been retired.
	existLegalOffM = "00000000-0000-4000-8000-000000000273"
)

func existingAdminRequest(membershipID string) access.BootstrapExistingAdminRequest {
	return access.BootstrapExistingAdminRequest{TenantCode: "a", MembershipID: membershipID}
}

// seedExistingShape adds the employments the refusal cases need. The
// retired-legal-entity organization comes from seedBootstrapShape, which this
// file reuses rather than duplicating.
func seedExistingShape(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	seedBootstrapShape(t, conn)
	run(t, conn, `INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary)
VALUES ($1,$2,$3,$4,'2020-01-01',false)`,
		existLegalOffM, tenantA, personA, bootLegalOffOrgID)
}

// existingAdminGrantRow loads the single grant a successful run must have made.
func existingAdminGrantRow(t *testing.T, conn *pgx.Conn, grantID string) (role string, scope *string, status, membershipID, orgID string) {
	t.Helper()
	err := conn.QueryRow(context.Background(), `
SELECT role,scope_organization_id::text,status,membership_id::text,membership_organization_id::text
FROM admin_grants WHERE tenant_id=$1 AND id=$2`, tenantA, grantID).
		Scan(&role, &scope, &status, &membershipID, &orgID)
	if err != nil {
		t.Fatal(err)
	}
	return role, scope, status, membershipID, orgID
}

func TestBootstrapExistingGroupAdminElevatesExistingEmployment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	result, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM))
	if err != nil {
		t.Fatal(err)
	}
	// Every identifier except GrantID is the one the operator named; the run
	// creates nothing else.
	if result.TenantID != tenantA || result.OrganizationID != orgA || result.UserID != personA || result.MembershipID != personM {
		t.Fatalf("unexpected identifiers: %+v", result)
	}
	if result.GrantID == "" {
		t.Fatalf("no grant id: %+v", result)
	}
	if bootstrapRowCount(t, conn, tenantA) != before+1 {
		t.Fatal("expected exactly one new row: the grant")
	}

	role, scope, status, membershipID, orgID := existingAdminGrantRow(t, conn, result.GrantID)
	if role != "group_admin" || scope != nil || status != "active" || membershipID != personM || orgID != orgA {
		t.Fatalf("created grant: role=%q scope=%v status=%q membership=%q org=%q", role, scope, status, membershipID, orgID)
	}

	// The audit row names the elevated person as its actor, and carries the
	// reason that tells this entry point apart from BootstrapGroupAdmin's.
	var action, resourceType, outcome, reason, actorID, actorMembership, resourceID string
	if err := conn.QueryRow(context.Background(), `
SELECT action,resource_type,outcome,reason,actor_user_id::text,acting_membership_id::text,resource_id::text
FROM audit_events WHERE tenant_id=$1 AND action='bootstrap_admin'`, tenantA).
		Scan(&action, &resourceType, &outcome, &reason, &actorID, &actorMembership, &resourceID); err != nil {
		t.Fatal(err)
	}
	if action != "bootstrap_admin" || resourceType != "admin_grant" || outcome != "allow" || reason != "bootstrap_existing" ||
		actorID != personA || actorMembership != personM || resourceID != result.GrantID {
		t.Fatalf("audit row: action=%q resource=%q outcome=%q reason=%q actor=%q membership=%q resource_id=%q",
			action, resourceType, outcome, reason, actorID, actorMembership, resourceID)
	}

	// The target already existed and may already hold a credential; the run must
	// leave it alone. Nothing is seeded here.
	var credentials int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM user_credentials WHERE tenant_id=$1 AND user_id=$2", tenantA, personA).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 0 {
		t.Fatalf("bootstrap wrote %d credentials for an existing person", credentials)
	}
}

// TestBootstrapExistingGroupAdminElevatedAdminCanAct is the end-to-end check:
// the whole point of the operation is that the elevated identity satisfies
// resolve() with no further repair, because the alternative is an administrator
// who cannot act.
func TestBootstrapExistingGroupAdminElevatedAdminCanAct(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	// Before the bootstrap this person has no authority at all.
	before := access.TrustedIdentity{TenantID: tenantA, UserID: personA, ActingMembershipID: personM}
	if _, err := svc.GetManagedPerson(context.Background(), before, adminA); err == nil {
		t.Fatal("a person without a grant should not be able to act yet")
	}

	result, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM))
	if err != nil {
		t.Fatal(err)
	}
	elevated := access.TrustedIdentity{
		TenantID:           result.TenantID,
		UserID:             result.UserID,
		ActingMembershipID: result.MembershipID,
	}
	if _, err := svc.GetManagedPerson(context.Background(), elevated, adminA); err != nil {
		t.Fatalf("elevated administrator cannot act: %v", err)
	}
	if _, err := svc.GrantAdminRole(context.Background(), elevated, access.GrantAdminRoleRequest{
		MembershipID:        personM2,
		Role:                "organization_admin",
		ScopeOrganizationID: orgA2,
	}); err != nil {
		t.Fatalf("elevated administrator cannot grant: %v", err)
	}
}

// TestBootstrapExistingGroupAdminAcceptsNonPrimaryEmployment pins a deliberate
// decision: resolve() never looks at is_primary, so requiring it would refuse an
// administrator the product would otherwise accept.
func TestBootstrapExistingGroupAdminAcceptsNonPrimaryEmployment(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	result, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM2))
	if err != nil {
		t.Fatal(err)
	}
	if result.OrganizationID != orgA2 || result.MembershipID != personM2 {
		t.Fatalf("unexpected identifiers: %+v", result)
	}
	if role, _, _, _, _ := existingAdminGrantRow(t, conn, result.GrantID); role != "group_admin" {
		t.Fatalf("role: %q", role)
	}
}

func TestBootstrapExistingGroupAdminRefusesSecondBootstrap(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrBootstrapAlreadyDone) {
		t.Fatalf("second bootstrap: want ErrBootstrapAlreadyDone, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
	if got := auditCount(t, conn, "bootstrap_admin", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

// TestBootstrapExistingGroupAdminRefusesMembershipOfAnotherTenant proves the
// membership is looked up inside the named tenant: the same row id owned by
// tenant B is invisible to a bootstrap of tenant A.
func TestBootstrapExistingGroupAdminRefusesMembershipOfAnotherTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personBM)); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("foreign membership: want ErrNotFound, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

// TestBootstrapExistingGroupAdminRefusesInactiveTarget walks the three ways an
// existing employment can fail what resolve() requires. The refusals write
// nothing, so each case restores the row and reuses the same schema; that is why
// this is one test rather than three.
func TestBootstrapExistingGroupAdminRefusesInactiveTarget(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	cases := []struct {
		name string
		sql  string
		args []any
	}{
		{"membership ended", "UPDATE user_organizations SET status='ended' WHERE tenant_id=$1 AND id=$2", []any{tenantA, personM}},
		{"user frozen", "UPDATE users SET status='frozen' WHERE tenant_id=$1 AND id=$2", []any{tenantA, personA}},
		{"employment ended", "UPDATE user_organizations SET effective_to='2021-01-01' WHERE tenant_id=$1 AND id=$2", []any{tenantA, personM}},
		{"employment not yet effective", "UPDATE user_organizations SET effective_from='2030-01-01',effective_to=NULL WHERE tenant_id=$1 AND id=$2", []any{tenantA, personM}},
		{"organization disabled", "UPDATE organizations SET status='disabled' WHERE tenant_id=$1 AND id=$2", []any{tenantA, orgA}},
	}
	for _, testCase := range cases {
		run(t, conn, testCase.sql, testCase.args...)
		if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrConflict) {
			t.Fatalf("%s: want ErrConflict, got %v", testCase.name, err)
		}
		if bootstrapRowCount(t, conn, tenantA) != before {
			t.Fatalf("%s: refused bootstrap wrote rows", testCase.name)
		}
		// Put the row back so the next case starts from the seeded shape.
		run(t, conn, "UPDATE user_organizations SET status='active',effective_from='2020-01-01',effective_to=NULL WHERE tenant_id=$1 AND id=$2", tenantA, personM)
		run(t, conn, "UPDATE users SET status='active' WHERE tenant_id=$1 AND id=$2", tenantA, personA)
		run(t, conn, "UPDATE organizations SET status='active' WHERE tenant_id=$1 AND id=$2", tenantA, orgA)
	}
}

// TestBootstrapExistingGroupAdminRefusesRetiredLegalEntity covers the one
// organization shape that can hold an employment but must not host an acting
// identity: a company whose legal entity has been retired. The service sees the
// legal entity through the same join and refuses with ErrConflict.
func TestBootstrapExistingGroupAdminRefusesRetiredLegalEntity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedExistingShape(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(existLegalOffM)); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("retired legal entity: want ErrConflict, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

// TestBootstrapExistingGroupAdminVirtualGroupMembershipCannotExist pins where the
// virtual-group defence actually lives. An employment inside a virtual group is
// not insertable at all (000001_group_foundation.up.sql raises 23514), so the
// service never has to guard against one; asserting the refusal here stops a
// later migration from quietly making the shape legal without a service change.
func TestBootstrapExistingGroupAdminVirtualGroupMembershipCannotExist(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedBootstrapShape(t, conn)
	before := bootstrapRowCount(t, conn, tenantA)

	reject(t, conn, `INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary)
VALUES ($1,$2,$3,$4,'2020-01-01',true)`, existVirtualM, tenantA, personA, bootVirtualOrgID)

	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused employment wrote rows")
	}
}

func TestBootstrapExistingGroupAdminRefusesUnknownTenantAndMembership(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	request := existingAdminRequest(personM)
	request.TenantCode = "nope"
	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), request); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown tenant: want ErrNotFound, got %v", err)
	}
	request = existingAdminRequest("00000000-0000-4000-8000-000000000999")
	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), request); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown membership: want ErrNotFound, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapExistingGroupAdminRefusesSuspendedTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	run(t, conn, "UPDATE tenants SET status='suspended' WHERE id=$1", tenantA)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("suspended tenant: want ErrConflict, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapExistingGroupAdminRejectsMalformedRequests(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	cases := []struct {
		name    string
		tenant  string
		members string
	}{
		{"empty tenant", "", personM},
		{"empty membership", "a", ""},
		{"whitespace tenant", "   ", personM},
		{"whitespace membership", "a", "   "},
		{"over-long tenant", bootLongCode, personM},
		{"NUL in tenant", "a\x00b", personM},
		{"NUL in membership", "a", personM + "\x00"},
	}
	for _, testCase := range cases {
		request := access.BootstrapExistingAdminRequest{TenantCode: testCase.tenant, MembershipID: testCase.members}
		if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), request); !errors.Is(err, access.ErrInvalidRequest) {
			t.Fatalf("%s: want ErrInvalidRequest, got %v", testCase.name, err)
		}
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("rejected request wrote rows")
	}
}

func TestBootstrapExistingGroupAdminRequiresDatabase(t *testing.T) {
	svc := access.Service{}
	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("no database: want ErrInvalidIdentity, got %v", err)
	}
}

// TestBootstrapExistingGroupAdminLetsTheDatabaseRejectAMalformedId records the
// package convention rather than a defect: ids are passed through as text and
// Postgres validates the uuid form, so the run fails without writing anything.
func TestBootstrapExistingGroupAdminLetsTheDatabaseRejectAMalformedId(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	_, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest("not-a-uuid"))
	if err == nil {
		t.Fatal("malformed membership id was accepted")
	}
	for _, sentinel := range []error{access.ErrInvalidRequest, access.ErrNotFound, access.ErrConflict, access.ErrBootstrapAlreadyDone} {
		if errors.Is(err, sentinel) {
			t.Fatalf("malformed id surfaced as %v, want a database error", sentinel)
		}
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("failed run wrote rows")
	}
}

func TestBootstrapExistingGroupAdminTrimsSurroundingWhitespace(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	request := access.BootstrapExistingAdminRequest{TenantCode: "  a\t", MembershipID: " " + personM + "\n"}
	result, err := svc.BootstrapExistingGroupAdmin(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if result.MembershipID != personM {
		t.Fatalf("membership id was not normalized: %q", result.MembershipID)
	}
}

// TestBootstrapExistingGroupAdminRollsBackWhenAuditFails proves invariant 1 for
// this path: the grant must not survive a failed audit.
func TestBootstrapExistingGroupAdminRollsBackWhenAuditFails(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	run(t, conn, "ALTER TABLE audit_events ADD CONSTRAINT reject_bootstrap_audit CHECK (action <> 'bootstrap_admin') NOT VALID")
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrAuditUnavailable) {
		t.Fatalf("audit failure: want ErrAuditUnavailable, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("grant committed without its audit record")
	}
}

// TestBootstrapExistingGroupAdminScopesToNamedTenant shows the once-per-tenant
// guard and the write are both tenant-scoped: a grant in tenant A does not block
// tenant B from getting its own first administrator, and a second tenant A run is
// still refused. The audit row lands only in the tenant that was bootstrapped.
func TestBootstrapExistingGroupAdminScopesToNamedTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); err != nil {
		t.Fatal(err)
	}
	// Tenant A now has an administrator. Tenant B has none, and must still get one.
	second, err := svc.BootstrapExistingGroupAdmin(context.Background(),
		access.BootstrapExistingAdminRequest{TenantCode: "b", MembershipID: personBM})
	if err != nil {
		t.Fatalf("tenant B refused because of tenant A's administrator: %v", err)
	}
	if second.TenantID != tenantB || second.OrganizationID != orgB || second.UserID != personB {
		t.Fatalf("unexpected identifiers: %+v", second)
	}

	// Tenant A's own guard is unaffected by tenant B's run.
	if _, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM)); !errors.Is(err, access.ErrBootstrapAlreadyDone) {
		t.Fatalf("tenant A second bootstrap: want ErrBootstrapAlreadyDone, got %v", err)
	}

	for _, want := range []struct {
		tenant string
		actor  string
	}{
		{tenantA, personA},
		{tenantB, personB},
	} {
		var action, outcome, reason, actorID, resourceID string
		if err := conn.QueryRow(context.Background(), `
SELECT action,outcome,reason,actor_user_id::text,resource_id::text
FROM audit_events WHERE tenant_id=$1 AND action='bootstrap_admin'`, want.tenant).
			Scan(&action, &outcome, &reason, &actorID, &resourceID); err != nil {
			t.Fatalf("tenant %s audit row: %v", want.tenant, err)
		}
		if action != "bootstrap_admin" || outcome != "allow" || reason != "bootstrap_existing" {
			t.Fatalf("tenant %s audit row: action=%q outcome=%q reason=%q", want.tenant, action, outcome, reason)
		}
		if actorID != want.actor {
			t.Fatalf("tenant %s audit actor: got %q want %q", want.tenant, actorID, want.actor)
		}
		if resourceID == "" {
			t.Fatalf("tenant %s audit row does not name the grant it created", want.tenant)
		}
	}
	// Exactly one bootstrap audit per tenant: tenant B's run wrote nothing into
	// tenant A beyond tenant A's own run.
	var audits int
	if err := conn.QueryRow(context.Background(), `
SELECT count(*) FROM audit_events WHERE action='bootstrap_admin'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Fatalf("bootstrap audit rows: got %d want 2, one per bootstrapped tenant", audits)
	}
}

// TestBootstrapExistingGroupAdminEffectiveFromIsTheRunClock pins the grant's
// effective_from to the service clock, so the window an administrator starts in
// is the one the operator observed, not the database's own now().
func TestBootstrapExistingGroupAdminEffectiveFromIsTheRunClock(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	result, err := svc.BootstrapExistingGroupAdmin(context.Background(), existingAdminRequest(personM))
	if err != nil {
		t.Fatal(err)
	}
	var from time.Time
	var to *time.Time
	if err := conn.QueryRow(context.Background(),
		"SELECT effective_from,effective_to FROM admin_grants WHERE tenant_id=$1 AND id=$2", tenantA, result.GrantID).
		Scan(&from, &to); err != nil {
		t.Fatal(err)
	}
	if !from.Equal(fixedTime) || to != nil {
		t.Fatalf("grant window: from=%v to=%v want from=%v to=nil", from, to, fixedTime)
	}
}
