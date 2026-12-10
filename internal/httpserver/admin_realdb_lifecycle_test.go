package httpserver_test

import (
	"context"
	"net/http"
	"testing"
)

// These tests settle a question the localauthtoken package comment left open:
// the token layer verifies statelessly and "does not re-check the account's
// current lockout/disabled state". Reading the code shows that re-validation
// does happen, but one level down — every management service funnels its
// authorization through access.Service.resolve, which requires tenant, user,
// membership, organization and legal entity to all be 'active' inside the
// request transaction. This gate proves that at runtime instead of arguing it:
// an access token that works stops working the moment the account is frozen
// through the real management API, and works again when the account is restored.
//
// The distinction that matters is 403 versus 401. A frozen account must produce
// 403 invalid_identity, not 401: 401 would mean the bearer middleware rejected
// the token, which would make the result indistinguishable from an expired or
// badly signed token. 403 proves authentication still succeeded and only the
// account lifecycle state revoked the identity.
//
// Identities, organizations and people below are fictional. Like the token-chain
// gate this file reuses tchainSetup rather than copying its fixture; that
// couples these assertions to that fixture's shape, which the acceptance record
// records as a known cost.
const (
	lifecycleColleagueName = "真库生命周期门禁同事管理员"
	lifecycleColleagueNo   = "TCHAIN-L001"
	lifecycleFrozen        = "frozen"
	lifecycleDeparted      = "departed"
	lifecycleActive        = "active"
	lifecycleUserPath      = "/api/v1/admin/users/"
	lifecycleSelfPath      = "/api/v1/me"
	lifecycleSearchPath    = "/api/v1/admin/users?q="
	lifecycleConflict      = "conflict"
)

// lifecycleColleagueIDs are the second group_admin's rows. Freezing the primary
// administrator would leave no active actor able to restore anyone, so the
// freeze/restore cycles run against this colleague and the primary
// administrator stays active throughout.
var (
	lifecycleColleagueUser       = "00000000-0000-4000-8000-000000000471"
	lifecycleColleagueMembership = "00000000-0000-4000-8000-000000000481"
	lifecycleColleagueGrant      = "00000000-0000-4000-8000-000000000491"
)

// lifecycleSeedColleagueAdmin adds a second group_admin to the seeded tenant.
func lifecycleSeedColleagueAdmin(t *testing.T, fixture tchainFixture) {
	t.Helper()
	stmts := []string{
		`INSERT INTO users (id, tenant_id, global_employee_no, display_name) VALUES ('` +
			lifecycleColleagueUser + `', '` + tchainTenant + `', '` + lifecycleColleagueNo + `', '` + lifecycleColleagueName + `')`,
		`INSERT INTO user_organizations (id, tenant_id, user_id, organization_id, effective_from, is_primary) VALUES ('` +
			lifecycleColleagueMembership + `', '` + tchainTenant + `', '` + lifecycleColleagueUser + `', '` + tchainOrg + `', '` + tchainCreatedAt + `', true)`,
		`INSERT INTO admin_grants (id, tenant_id, membership_id, membership_organization_id, role, effective_from) VALUES ('` +
			lifecycleColleagueGrant + `', '` + tchainTenant + `', '` + lifecycleColleagueMembership + `', '` + tchainOrg + `', 'group_admin', '` + tchainCreatedAt + `')`,
	}
	for _, statement := range stmts {
		if _, err := fixture.conn.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// lifecycleSetStatus changes a user's lifecycle state through the real management
// API, authenticated with the acting administrator's genuine token.
func lifecycleSetStatus(t *testing.T, fixture tchainFixture, actorToken, targetUserID, status string) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler, tchainAdminRequest(http.MethodPatch,
		lifecycleUserPath+targetUserID, actorToken, `{"status":"`+status+`"}`))
	tchainStatus(t, recorder, http.StatusNoContent)
}

// lifecycleAssertReachable asserts the management surface answers 200. It is the
// positive control: without it, a later "the token stopped working" observation
// would be indistinguishable from a route that never worked at all.
func lifecycleAssertReachable(t *testing.T, fixture tchainFixture, token, membershipID string) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, lifecycleSearchPath+"TCHAIN", token, membershipID, ""))
	tchainStatus(t, recorder, http.StatusOK)
}

// lifecycleAssertColleagueReachable is the same positive control for the
// colleague, whose employee number is the distinguishing search term.
func lifecycleAssertColleagueReachable(t *testing.T, fixture tchainFixture, token string) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, lifecycleSearchPath+lifecycleColleagueNo, token, lifecycleColleagueMembership, ""))
	tchainStatus(t, recorder, http.StatusOK)
}

// lifecycleAssertRevoked asserts the identity is rejected as invalid rather than
// unauthenticated. The 403-versus-401 split is the substance of the assertion.
func lifecycleAssertRevoked(t *testing.T, fixture tchainFixture, token, membershipID string) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, lifecycleSearchPath+"TCHAIN", token, membershipID, ""))
	tchainStatus(t, recorder, http.StatusForbidden)
	tchainErrorCode(t, recorder, "invalid_identity")
}

// lifecycleAssertSelfStatus drives /api/v1/me and asserts its status. That route
// deliberately rejects the X-Acting-Membership-ID header, so it carries the
// bearer token alone; it is served by policystore.Service.GetSelfContext, a
// different service with its own status predicate.
func lifecycleAssertSelfStatus(t *testing.T, fixture tchainFixture, token string, want int) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, lifecycleSelfPath, token, "", ""))
	tchainStatus(t, recorder, want)
	if want == http.StatusForbidden {
		tchainErrorCode(t, recorder, "invalid_identity")
	}
}

// TestRealDatabaseTokenChainRevokesFrozenAdministrator freezes the acting
// administrator with its own still-valid token and then reuses that exact token.
// Self-freeze is the sharpest form of the claim: the token that performed the
// freeze is the token that must stop working, so neither a second credential nor
// a fresh issuance can explain the revocation.
func TestRealDatabaseTokenChainRevokesFrozenAdministrator(t *testing.T) {
	fixture := tchainSetup(t)

	lifecycleAssertReachable(t, fixture, fixture.adminToken, tchainAdminMembership)
	lifecycleAssertSelfStatus(t, fixture, fixture.adminToken, http.StatusOK)

	lifecycleSetStatus(t, fixture, fixture.adminToken, tchainAdminUser, lifecycleFrozen)

	lifecycleAssertRevoked(t, fixture, fixture.adminToken, tchainAdminMembership)
	lifecycleAssertSelfStatus(t, fixture, fixture.adminToken, http.StatusForbidden)
}

// TestRealDatabaseTokenChainFreezeAndRestoreCycle freezes a colleague and
// restores them, reusing the colleague's single token throughout. Restoring to
// active is a legal transition, so the token must work again: this is what
// distinguishes lifecycle-driven revocation from a one-way kill that a cache or
// a revocation list would also produce.
func TestRealDatabaseTokenChainFreezeAndRestoreCycle(t *testing.T) {
	fixture := tchainSetup(t)
	lifecycleSeedColleagueAdmin(t, fixture)
	colleagueToken := tchainIssue(t, fixture.signer, lifecycleColleagueUser)

	lifecycleAssertColleagueReachable(t, fixture, colleagueToken)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleFrozen)
	lifecycleAssertRevoked(t, fixture, colleagueToken, lifecycleColleagueMembership)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleActive)
	lifecycleAssertColleagueReachable(t, fixture, colleagueToken)
}

// TestRealDatabaseTokenChainDepartedIsTerminal applies the terminal lifecycle
// state. A departed user cannot be restored through the management surface, so
// the revocation has to hold on its own with no later transition available.
func TestRealDatabaseTokenChainDepartedIsTerminal(t *testing.T) {
	fixture := tchainSetup(t)
	lifecycleSeedColleagueAdmin(t, fixture)
	colleagueToken := tchainIssue(t, fixture.signer, lifecycleColleagueUser)

	lifecycleAssertColleagueReachable(t, fixture, colleagueToken)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleDeparted)
	lifecycleAssertRevoked(t, fixture, colleagueToken, lifecycleColleagueMembership)

	// departed is terminal: the surface must refuse to undo it, so the colleague's
	// token cannot come back through a restore.
	recorder := tchainServe(t, fixture.handler, tchainAdminRequest(http.MethodPatch,
		lifecycleUserPath+lifecycleColleagueUser, fixture.adminToken, `{"status":"`+lifecycleActive+`"}`))
	tchainStatus(t, recorder, http.StatusConflict)
	tchainErrorCode(t, recorder, lifecycleConflict)
	lifecycleAssertRevoked(t, fixture, colleagueToken, lifecycleColleagueMembership)
}

// TestRealDatabaseTokenChainFreezeIsScopedToOneAccount guards against an
// implementation that revokes too much. Freezing one account must not disturb
// another active administrator's token; a blanket rule that any frozen user
// breaks authentication would pass the tests above and fail here.
func TestRealDatabaseTokenChainFreezeIsScopedToOneAccount(t *testing.T) {
	fixture := tchainSetup(t)
	lifecycleSeedColleagueAdmin(t, fixture)
	colleagueToken := tchainIssue(t, fixture.signer, lifecycleColleagueUser)

	lifecycleAssertColleagueReachable(t, fixture, colleagueToken)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleFrozen)

	lifecycleAssertReachable(t, fixture, fixture.adminToken, tchainAdminMembership)
	lifecycleAssertSelfStatus(t, fixture, fixture.adminToken, http.StatusOK)
	lifecycleAssertRevoked(t, fixture, colleagueToken, lifecycleColleagueMembership)
}

// TestRealDatabaseTokenChainRecordsFreezeInAudit ties the revocation to an
// auditable cause: the freeze that revoked the token is itself recorded with the
// real actor, in the same transaction as the state change (invariant 1). Only
// allow rows are considered, because deny rows are written for every refusal.
func TestRealDatabaseTokenChainRecordsFreezeInAudit(t *testing.T) {
	fixture := tchainSetup(t)
	lifecycleSeedColleagueAdmin(t, fixture)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleFrozen)

	query := `SELECT actor_user_id::text, acting_membership_id::text, reason FROM audit_events
WHERE tenant_id='` + tchainTenant + `' AND outcome='allow' AND action='user_update'
  AND resource_type='user' AND resource_id='` + lifecycleColleagueUser + `'`
	scan, err := fixture.conn.Query(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer scan.Close()
	var count int
	var actor, membership, reason string
	for scan.Next() {
		if err := scan.Scan(&actor, &membership, &reason); err != nil {
			t.Fatal(err)
		}
		count++
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("allow audit rows for the freeze = %d, want exactly 1", count)
	}
	if actor != tchainAdminUser {
		t.Fatalf("audit actor = %q, want the acting administrator %q", actor, tchainAdminUser)
	}
	if membership != tchainAdminMembership {
		t.Fatalf("audit acting membership = %q, want %q", membership, tchainAdminMembership)
	}
	if reason != "scope_granted" {
		t.Fatalf("audit reason = %q, want %q", reason, "scope_granted")
	}
}

// TestRealDatabaseTokenChainUntouchedAccountKeepsWorking keeps the positive
// control honest for the whole file: after a colleague has been frozen and then
// departed, an administrator who was never touched still has a working token on
// both routes.
func TestRealDatabaseTokenChainUntouchedAccountKeepsWorking(t *testing.T) {
	fixture := tchainSetup(t)
	lifecycleSeedColleagueAdmin(t, fixture)

	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleFrozen)
	lifecycleSetStatus(t, fixture, fixture.adminToken, lifecycleColleagueUser, lifecycleDeparted)

	lifecycleAssertReachable(t, fixture, fixture.adminToken, tchainAdminMembership)
	lifecycleAssertSelfStatus(t, fixture, fixture.adminToken, http.StatusOK)
}
