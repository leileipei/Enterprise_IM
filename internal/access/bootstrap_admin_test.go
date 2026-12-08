package access_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

const (
	// bootVirtualOrgID is a virtual group: no legal entity, so it cannot host an
	// acting identity that resolve() can load.
	bootVirtualOrgID = "00000000-0000-4000-8000-000000000262"
	// bootLegalOffID is a retired legal entity, and bootLegalOffOrgID the
	// organization that hangs under it.
	bootLegalOffID    = "00000000-0000-4000-8000-000000000263"
	bootLegalOffOrgID = "00000000-0000-4000-8000-000000000264"
	// bootGrantRowID is the pre-existing grant that makes a bootstrap redundant.
	bootGrantRowID = "00000000-0000-4000-8000-000000000265"
	// bootLongCode is longer than maxBootstrapTenantCode / maxBootstrapOrgCode.
	bootLongCode = "01234567890123456789012345678901234567890123456789012345678901234"
)

var (
	// bootLongEmployeeNo is longer than maxCreateUserEmployeeNo (128).
	bootLongEmployeeNo = strings.Repeat("1", 129)
	// bootLongDisplayName is longer than maxCreateUserDisplayNam (200).
	bootLongDisplayName = strings.Repeat("名", 201)
)

func bootstrapRequest() access.BootstrapAdminRequest {
	return access.BootstrapAdminRequest{
		TenantCode:       "a",
		OrganizationCode: "a",
		GlobalEmployeeNo: "BOOT01",
		DisplayName:      "引导管理员",
	}
}

// bootstrapRowCount totals every row a bootstrap run may create, so a refusal can
// be shown to have written nothing at all.
func bootstrapRowCount(t *testing.T, conn *pgx.Conn, tenantID string) int {
	t.Helper()
	var count int
	err := conn.QueryRow(context.Background(), `
SELECT (SELECT count(*) FROM users WHERE tenant_id=$1)
     + (SELECT count(*) FROM user_organizations WHERE tenant_id=$1)
     + (SELECT count(*) FROM admin_grants WHERE tenant_id=$1)`, tenantID).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// seedBootstrapShape adds the organizations the bootstrap cases need: a virtual
// group (no legal entity) and a company whose legal entity is retired.
func seedBootstrapShape(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	run(t, conn, `INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name)
VALUES ($1,$2,NULL,'virtual_group','vg','虚拟集团')`, bootVirtualOrgID, tenantA)
	run(t, conn, `INSERT INTO legal_entities (id,tenant_id,code,name,status)
VALUES ($1,$2,'lo-legal','停用法人','disabled')`, bootLegalOffID, tenantA)
	run(t, conn, `INSERT INTO organizations (id,tenant_id,legal_entity_id,org_type,code,name)
VALUES ($1,$2,$3,'company','lo','法人停用的公司')`, bootLegalOffOrgID, tenantA, bootLegalOffID)
}

func TestBootstrapGroupAdminProvisionsUserMembershipAndGrant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	result, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.TenantID != tenantA || result.OrganizationID != orgA {
		t.Fatalf("scoped identifiers: %+v", result)
	}
	if result.UserID == "" || result.MembershipID == "" || result.GrantID == "" {
		t.Fatalf("missing generated identifiers: %+v", result)
	}
	if bootstrapRowCount(t, conn, tenantA) != before+3 {
		t.Fatal("expected exactly three new rows")
	}

	var status, employeeNo, displayName string
	if err := conn.QueryRow(context.Background(),
		"SELECT status,global_employee_no,display_name FROM users WHERE tenant_id=$1 AND id=$2",
		tenantA, result.UserID).Scan(&status, &employeeNo, &displayName); err != nil {
		t.Fatal(err)
	}
	if status != "active" || employeeNo != "BOOT01" || displayName != "引导管理员" {
		t.Fatalf("created user: status=%q employee_no=%q display_name=%q", status, employeeNo, displayName)
	}

	var membershipOrgID string
	var isPrimary bool
	var membershipStatus string
	var effectiveTo *time.Time
	var from time.Time
	if err := conn.QueryRow(context.Background(), `
SELECT organization_id,is_primary,status,effective_from,effective_to FROM user_organizations
WHERE tenant_id=$1 AND id=$2`, tenantA, result.MembershipID).
		Scan(&membershipOrgID, &isPrimary, &membershipStatus, &from, &effectiveTo); err != nil {
		t.Fatal(err)
	}
	if membershipOrgID != orgA || !isPrimary || membershipStatus != "active" || effectiveTo != nil || !from.Equal(fixedTime) {
		t.Fatalf("created membership: org=%q primary=%v status=%q from=%v to=%v",
			membershipOrgID, isPrimary, membershipStatus, from, effectiveTo)
	}

	var role string
	var scope *string
	var grantStatus string
	var grantOrgID string
	if err := conn.QueryRow(context.Background(), `
SELECT role,scope_organization_id::text,status,membership_organization_id FROM admin_grants
WHERE tenant_id=$1 AND id=$2`, tenantA, result.GrantID).
		Scan(&role, &scope, &grantStatus, &grantOrgID); err != nil {
		t.Fatal(err)
	}
	if role != "group_admin" || scope != nil || grantStatus != "active" || grantOrgID != orgA {
		t.Fatalf("created grant: role=%q scope=%v status=%q membership_org=%q", role, scope, grantStatus, grantOrgID)
	}

	var action, resourceType, outcome, reason, actorID, actorMembership string
	if err := conn.QueryRow(context.Background(), `
SELECT action,resource_type,outcome,reason,actor_user_id::text,acting_membership_id::text FROM audit_events
WHERE tenant_id=$1 AND action='bootstrap_admin'`, tenantA).
		Scan(&action, &resourceType, &outcome, &reason, &actorID, &actorMembership); err != nil {
		t.Fatal(err)
	}
	if action != "bootstrap_admin" || resourceType != "admin_grant" || outcome != "allow" || reason != "bootstrap" ||
		actorID != result.UserID || actorMembership != result.MembershipID {
		t.Fatalf("audit row: action=%q resource=%q outcome=%q reason=%q actor=%q membership=%q",
			action, resourceType, outcome, reason, actorID, actorMembership)
	}
}

// TestBootstrapGroupAdminCreatedAdminCanAct is the end-to-end check: the identity
// the bootstrap produced must satisfy resolve() without any further repair.
func TestBootstrapGroupAdminCreatedAdminCanAct(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	result, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	created := access.TrustedIdentity{
		TenantID:           result.TenantID,
		UserID:             result.UserID,
		ActingMembershipID: result.MembershipID,
	}
	// The same seeded person is invisible before the bootstrap and visible after,
	// because the new principal is a group_admin with an unscoped grant.
	if _, err := svc.GetManagedPerson(context.Background(), created, adminA); err != nil {
		t.Fatalf("bootstrapped administrator cannot act: %v", err)
	}
	if _, err := svc.GrantAdminRole(context.Background(), created, access.GrantAdminRoleRequest{
		MembershipID:        personM,
		Role:                "organization_admin",
		ScopeOrganizationID: orgA2,
	}); err != nil {
		t.Fatalf("bootstrapped administrator cannot grant: %v", err)
	}
}

func TestBootstrapGroupAdminRefusesSecondBootstrap(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedCredentialAdmin(t, conn, "group_admin", "")
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrBootstrapAlreadyDone) {
		t.Fatalf("second bootstrap: want ErrBootstrapAlreadyDone, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
	if got := auditCount(t, conn, "bootstrap_admin", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

// TestBootstrapGroupAdminRefusesAfterGrantRevoked pins the one-shot guard to
// "any grant row", not "any active grant": a revoked grant still proves the
// tenant was bootstrapped once.
func TestBootstrapGroupAdminRefusesAfterGrantRevoked(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from)
VALUES ($1,$2,$3,$4,'group_admin','2020-01-01')`, bootGrantRowID, tenantA, adminM, orgA)
	run(t, conn, "UPDATE admin_grants SET status='revoked' WHERE tenant_id=$1 AND id=$2", tenantA, bootGrantRowID)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrBootstrapAlreadyDone) {
		t.Fatalf("revoked-only tenant: want ErrBootstrapAlreadyDone, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapGroupAdminRefusesUnknownAndSuspendedTenant(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	unknown := bootstrapRequest()
	unknown.TenantCode = "no-such-tenant"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), unknown); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown tenant: want ErrNotFound, got %v", err)
	}

	run(t, conn, "UPDATE tenants SET status='suspended' WHERE id=$1", tenantA)
	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("suspended tenant: want ErrConflict, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapGroupAdminRefusesUnknownAndInactiveOrganization(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	unknown := bootstrapRequest()
	unknown.OrganizationCode = "no-such-org"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), unknown); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown organization: want ErrNotFound, got %v", err)
	}
	// The organization exists in tenantB under code 'b': naming it from tenantA
	// must not find it.
	crossTenant := bootstrapRequest()
	crossTenant.OrganizationCode = "b"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), crossTenant); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("other tenant's organization: want ErrNotFound, got %v", err)
	}

	run(t, conn, "UPDATE organizations SET status='disabled' WHERE tenant_id=$1 AND id=$2", tenantA, orgA)
	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("disabled organization: want ErrConflict, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapGroupAdminRefusesVirtualGroupAndRetiredLegalEntity(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	seedBootstrapShape(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	// A virtual group has no legal entity, so the inner join hides it entirely.
	virtual := bootstrapRequest()
	virtual.OrganizationCode = "vg"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), virtual); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("virtual group: want ErrNotFound, got %v", err)
	}

	retired := bootstrapRequest()
	retired.OrganizationCode = "lo"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), retired); !errors.Is(err, access.ErrConflict) {
		t.Fatalf("retired legal entity: want ErrConflict, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}
}

func TestBootstrapGroupAdminRefusesTakenEmployeeNo(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)
	// tenantB already holds the seeded person and their membership.
	beforeB := bootstrapRowCount(t, conn, tenantB)

	taken := bootstrapRequest()
	taken.GlobalEmployeeNo = "A001"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), taken); !errors.Is(err, access.ErrEmployeeNoTaken) {
		t.Fatalf("taken employee number: want ErrEmployeeNoTaken, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("refused bootstrap wrote rows")
	}

	// A second tenant may reuse the same number: uniqueness is per tenant.
	other := bootstrapRequest()
	other.TenantCode = "b"
	other.OrganizationCode = "b"
	other.GlobalEmployeeNo = "A001"
	other.DisplayName = "其他集团引导管理员"
	if _, err := svc.BootstrapGroupAdmin(context.Background(), other); err != nil {
		t.Fatalf("same number in another tenant: %v", err)
	}
	if got := bootstrapRowCount(t, conn, tenantB); got != beforeB+3 {
		t.Fatalf("tenantB rows: got %d want %d", got, beforeB+3)
	}
	if got := bootstrapRowCount(t, conn, tenantA); got != before {
		t.Fatalf("tenantA rows changed: got %d want %d", got, before)
	}
}

func TestBootstrapGroupAdminRejectsMalformedRequests(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	cases := map[string]func(*access.BootstrapAdminRequest){
		"tenant empty":              func(r *access.BootstrapAdminRequest) { r.TenantCode = "" },
		"tenant blank":              func(r *access.BootstrapAdminRequest) { r.TenantCode = "   " },
		"tenant over long":          func(r *access.BootstrapAdminRequest) { r.TenantCode = bootLongCode },
		"tenant NUL":                func(r *access.BootstrapAdminRequest) { r.TenantCode = "a\x00" },
		"organization empty":        func(r *access.BootstrapAdminRequest) { r.OrganizationCode = "" },
		"organization over long":    func(r *access.BootstrapAdminRequest) { r.OrganizationCode = bootLongCode },
		"organization NUL":          func(r *access.BootstrapAdminRequest) { r.OrganizationCode = "a\x00" },
		"employee number empty":     func(r *access.BootstrapAdminRequest) { r.GlobalEmployeeNo = "" },
		"employee number over long": func(r *access.BootstrapAdminRequest) { r.GlobalEmployeeNo = bootLongEmployeeNo },
		"employee number NUL":       func(r *access.BootstrapAdminRequest) { r.GlobalEmployeeNo = "A\x0001" },
		"display name empty":        func(r *access.BootstrapAdminRequest) { r.DisplayName = "" },
		"display name over long":    func(r *access.BootstrapAdminRequest) { r.DisplayName = bootLongDisplayName },
		"display name NUL":          func(r *access.BootstrapAdminRequest) { r.DisplayName = "引导\x00管理员" },
	}
	for name, mutate := range cases {
		req := bootstrapRequest()
		mutate(&req)
		if _, err := svc.BootstrapGroupAdmin(context.Background(), req); !errors.Is(err, access.ErrInvalidRequest) {
			t.Errorf("%s: want ErrInvalidRequest, got %v", name, err)
		}
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("malformed bootstrap wrote rows")
	}
	if got := auditCount(t, conn, "bootstrap_admin", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

func TestBootstrapGroupAdminTrimsSurroundingWhitespace(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)

	req := access.BootstrapAdminRequest{
		TenantCode:       "  a  ",
		OrganizationCode: "\ta\n",
		GlobalEmployeeNo: " BOOT02 ",
		DisplayName:      " 引导管理员二 ",
	}
	if _, err := svc.BootstrapGroupAdmin(context.Background(), req); err != nil {
		t.Fatalf("padded request: %v", err)
	}
	var employeeNo, displayName string
	var userID string
	if err := conn.QueryRow(context.Background(), `
SELECT u.global_employee_no,u.display_name,u.id::text FROM users u
JOIN tenants t ON t.id=u.tenant_id WHERE t.code='a' AND u.global_employee_no LIKE '%BOOT02%'`).
		Scan(&employeeNo, &displayName, &userID); err != nil {
		t.Fatal(err)
	}
	if employeeNo != "BOOT02" || displayName != "引导管理员二" || userID == "" {
		t.Fatalf("stored values not trimmed: employee_no=%q display_name=%q", employeeNo, displayName)
	}
}

func TestBootstrapGroupAdminRequiresDatabase(t *testing.T) {
	svc := access.Service{}
	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrInvalidIdentity) {
		t.Fatalf("no database: want ErrInvalidIdentity, got %v", err)
	}
}

// TestBootstrapGroupAdminRollsBackWhenAuditFails proves invariant 1 for the
// bootstrap path: an audit failure takes the user, membership, and grant down
// with it.
func TestBootstrapGroupAdminRollsBackWhenAuditFails(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	run(t, conn, "ALTER TABLE audit_events ADD CONSTRAINT reject_bootstrap_audit CHECK (action <> 'bootstrap_admin') NOT VALID")
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); !errors.Is(err, access.ErrAuditUnavailable) {
		t.Fatalf("audit failure: want ErrAuditUnavailable, got %v", err)
	}
	if bootstrapRowCount(t, conn, tenantA) != before {
		t.Fatal("bootstrap committed without its audit record")
	}
}

// TestBootstrapGroupAdminCreatesNoCredential records the boundary: the command
// provisions identity and authority, never a way to authenticate.
func TestBootstrapGroupAdminCreatesNoCredential(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)

	result, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest())
	if err != nil {
		t.Fatal(err)
	}
	var credentials int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM user_credentials WHERE tenant_id=$1 AND user_id=$2",
		tenantA, result.UserID).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 0 {
		t.Fatalf("bootstrap created %d credentials", credentials)
	}
}

func TestBootstrapGroupAdminScopesEverythingToTenantB(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	svc := credentialService(conn)
	// Both tenants already hold the seeded people and memberships.
	beforeA := bootstrapRowCount(t, conn, tenantA)
	beforeB := bootstrapRowCount(t, conn, tenantB)

	req := bootstrapRequest()
	req.TenantCode = "b"
	req.OrganizationCode = "b"
	req.GlobalEmployeeNo = "BOOT03"
	req.DisplayName = "B 集团引导管理员"
	result, err := svc.BootstrapGroupAdmin(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.TenantID != tenantB || result.OrganizationID != orgB {
		t.Fatalf("tenantB identifiers: %+v", result)
	}
	if got := bootstrapRowCount(t, conn, tenantB); got != beforeB+3 {
		t.Fatalf("tenantB rows: got %d want %d", got, beforeB+3)
	}
	if got := bootstrapRowCount(t, conn, tenantA); got != beforeA {
		t.Fatalf("tenantA rows: got %d want %d", got, beforeA)
	}
	var actorTenant string
	if err := conn.QueryRow(context.Background(),
		"SELECT tenant_id::text FROM audit_events WHERE tenant_id=$1 AND action='bootstrap_admin'", tenantB).
		Scan(&actorTenant); err != nil {
		t.Fatal(err)
	}
	if actorTenant != tenantB {
		t.Fatalf("audit tenant: got %q want %q", actorTenant, tenantB)
	}
	// A grant in tenantB does not make tenantA bootstrapped.
	if _, err := svc.BootstrapGroupAdmin(context.Background(), bootstrapRequest()); err != nil {
		t.Fatalf("tenantA still bootstrappable: %v", err)
	}
}

// TestBootstrapGroupAdminSeedsInitialCredential covers the optional half of the
// bootstrap: with an InitialPassword the run must leave the new administrator able
// to authenticate locally, and exactly one credential row.
func TestBootstrapGroupAdminSeedsInitialCredential(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	req := bootstrapRequest()
	req.InitialPassword = strongPassword
	result, err := svc.BootstrapGroupAdmin(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !result.CredentialSet {
		t.Fatal("CredentialSet is false although a password was supplied")
	}
	// The credential rides along with the three rows the plain bootstrap writes.
	if got := bootstrapRowCount(t, conn, tenantA); got != before+3 {
		t.Fatalf("identity rows: got %d want %d", got, before+3)
	}

	var credentials int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM user_credentials WHERE tenant_id=$1 AND user_id=$2",
		tenantA, result.UserID).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 1 {
		t.Fatalf("credential rows: got %d want 1", credentials)
	}

	hash, status, failed, locked, updated := storedCredential(t, conn, result.UserID)
	if status != "active" || failed != 0 || locked != nil || !updated.Equal(fixedTime) {
		t.Fatalf("credential state: status=%q failed=%d locked=%v updated=%v", status, failed, locked, updated)
	}
	// The stored digest must be the one the operator's password produces, and it
	// must be scoped to the tenant the bootstrap ran in.
	match, err := credential.VerifyPassword(strongPassword, hash)
	if err != nil || !match {
		t.Fatalf("stored digest does not verify the supplied password: match=%v err=%v", match, err)
	}
	var tenantID string
	if err := conn.QueryRow(context.Background(),
		"SELECT tenant_id::text FROM user_credentials WHERE user_id=$1", result.UserID).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if tenantID != tenantA {
		t.Fatalf("credential tenant: got %q want %q", tenantID, tenantA)
	}
}

// TestBootstrapGroupAdminSeedsWithoutExtraAuditRow pins the audit shape: the
// credential is part of the bootstrap action, so the run writes the single
// bootstrap_admin row and nothing else.
func TestBootstrapGroupAdminSeedsWithoutExtraAuditRow(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)

	req := bootstrapRequest()
	req.InitialPassword = otherPassword
	result, err := svc.BootstrapGroupAdmin(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got := auditCount(t, conn, "bootstrap_admin", "allow"); got != 1 {
		t.Fatalf("bootstrap audits: got %d want 1", got)
	}
	if got := auditCount(t, conn, "credential_set", "allow"); got != 0 {
		t.Fatalf("credential audits: got %d want 0", got)
	}
	var total int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND actor_user_id=$2",
		tenantA, result.UserID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("audit rows for the created administrator: got %d want 1", total)
	}
}

// TestBootstrapGroupAdminRollsBackCredentialWhenAuditFails is the invariant-1
// proof for the new path: a failed audit must take the credential down with the
// user, the membership, and the grant. Leaving the credential behind would strand
// an account the operator believes was created.
func TestBootstrapGroupAdminRollsBackCredentialWhenAuditFails(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	run(t, conn, "ALTER TABLE audit_events ADD CONSTRAINT reject_boot_cred_audit CHECK (action <> 'bootstrap_admin') NOT VALID")
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	req := bootstrapRequest()
	req.InitialPassword = strongPassword
	if _, err := svc.BootstrapGroupAdmin(context.Background(), req); !errors.Is(err, access.ErrAuditUnavailable) {
		t.Fatalf("audit failure: want ErrAuditUnavailable, got %v", err)
	}
	if got := bootstrapRowCount(t, conn, tenantA); got != before {
		t.Fatalf("identity rows changed: got %d want %d", got, before)
	}
	var credentials int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM user_credentials WHERE tenant_id=$1", tenantA).Scan(&credentials); err != nil {
		t.Fatal(err)
	}
	if credentials != 0 {
		t.Fatalf("credentials committed without the audit record: got %d want 0", credentials)
	}
}

// TestBootstrapGroupAdminRejectsShortInitialPassword checks the storage-layer floor
// is enforced before anything is written.
func TestBootstrapGroupAdminRejectsShortInitialPassword(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)
	before := bootstrapRowCount(t, conn, tenantA)

	req := bootstrapRequest()
	req.InitialPassword = tooShortPassword
	if _, err := svc.BootstrapGroupAdmin(context.Background(), req); !errors.Is(err, access.ErrPasswordTooShort) {
		t.Fatalf("short password: want ErrPasswordTooShort, got %v", err)
	}
	if got := bootstrapRowCount(t, conn, tenantA); got != before {
		t.Fatalf("rows changed: got %d want %d", got, before)
	}
	if got := auditCount(t, conn, "bootstrap_admin", "allow"); got != 0 {
		t.Fatalf("allow audits: got %d want 0", got)
	}
}

// TestBootstrapGroupAdminDoesNotTrimTheInitialPassword guards the one field in the
// request that is deliberately left alone: trimming would silently change the
// secret the operator typed.
func TestBootstrapGroupAdminDoesNotTrimTheInitialPassword(t *testing.T) {
	conn := testDB(t)
	seedAccess(t, conn)
	applyCredentialMigration(t, conn)
	svc := credentialService(conn)

	const padded = "  " + strongPassword + "  "
	req := bootstrapRequest()
	req.GlobalEmployeeNo = "BOOT04"
	req.InitialPassword = padded
	result, err := svc.BootstrapGroupAdmin(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	hash, _, _, _, _ := storedCredential(t, conn, result.UserID)
	trimmed, err := credential.VerifyPassword(strongPassword, hash)
	if err != nil || trimmed {
		t.Fatalf("stored digest matches the trimmed password: trimmed=%v err=%v", trimmed, err)
	}
	exact, err := credential.VerifyPassword(padded, hash)
	if err != nil || !exact {
		t.Fatalf("stored digest does not match the password as typed: match=%v err=%v", exact, err)
	}
}
