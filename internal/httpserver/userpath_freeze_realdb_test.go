package httpserver_test

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

// These tests pin the freeze enforcement on the ordinary user paths — starting a
// direct conversation and listing conversations — through the production
// assembly: a genuinely issued RS256 token, the real access.Service deciding the
// freezing administrator's write, and the real policystore.Service deciding the
// conversation. The management-side freeze gate is covered by
// admin_realdb_tokenchain_test.go; what is new here is that the *denied* request
// comes from the frozen account's own, still-valid token, so the only thing that
// can turn it down is the per-request membership recheck in policystore.
//
// This file repeats the token-chain fixture rather than sharing it, for the same
// reason admin_realdb_tokenchain_test.go does: localauthtoken imports httpserver,
// so an in-package test could not import it back. The migration set differs too —
// the conversation paths need 000003 (policy store) and 000005 (direct
// conversations) on top of 000001 and 000002, and the conversation paths write no
// messages, so 000006 and later stay out. Every identity, organization and person
// below is fictional, and the gate stays closed unless IM_TEST_DATABASE_URL names
// a database.
const (
	upathTenant             = "00000000-0000-4000-8000-000000000501"
	upathLegal              = "00000000-0000-4000-8000-000000000502"
	upathOrg                = "00000000-0000-4000-8000-000000000503"
	upathActorUser          = "00000000-0000-4000-8000-000000000504"
	upathOperatorUser       = "00000000-0000-4000-8000-000000000505"
	upathTargetUser         = "00000000-0000-4000-8000-000000000506"
	upathActorMembership    = "00000000-0000-4000-8000-000000000507"
	upathOperatorMembership = "00000000-0000-4000-8000-000000000508"
	upathTargetMembership   = "00000000-0000-4000-8000-000000000509"
	upathActorGrant         = "00000000-0000-4000-8000-000000000510"
	upathOperatorGrant      = "00000000-0000-4000-8000-000000000511"
	upathKid                = "upath-key-2026"
	upathCreatedAt          = "2020-01-01T00:00:00Z"
	upathActorEmployeeNo    = "UPATH-A001"
	upathOperatorEmployeeNo = "UPATH-O001"
	upathTargetEmployeeNo   = "UPATH-T001"
	upathAuditAction        = "conversation_start"
	upathAuditDenyReason    = "invalid_identity"
)

var upathNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type upathConversationBody struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	LastSeq        int64  `json:"last_seq"`
	PolicyVersion  *int64 `json:"policy_version"`
	CrossLegal     bool   `json:"cross_legal"`
	DecisionReason string `json:"decision_reason"`
}

type upathAuditRow struct {
	ActorUserID        string
	ActingMembershipID string
	ResourceType       string
	ResourceID         string
	Reason             string
}

// upathConn gives this test a private schema with its own copy of the four
// migrations the conversation paths touch, so it never shares state with the
// in-package gate, with the token-chain gate, or with a concurrent test.
func upathConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("IM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set IM_TEST_DATABASE_URL to run the user-path freeze gate")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("im_httpuser_upath_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		conn.Close(ctx)
	})
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"../../db/migrations/000001_group_foundation.up.sql",
		"../../db/migrations/000002_admin_access.up.sql",
		"../../db/migrations/000003_policy_store.up.sql",
		"../../db/migrations/000005_direct_conversations.up.sql",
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

// upathSeed plants one tenant, one legal entity, one organization and three
// people in it: the actor who starts conversations and gets frozen, the operator
// who performs the freeze, and the conversation target. All three memberships
// start in 2020 and stay open, so the effective-time window is never the reason a
// request is refused. No policy rules are seeded on purpose: same-organization
// peers with an empty rule set evaluate to allowed, which keeps the only variable
// under test in users.status.
func upathSeed(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	const insert = `INSERT INTO %s (%s) VALUES (%s)`
	stmts := []string{
		fmt.Sprintf(insert, "tenants", "id, code, name",
			"'"+upathTenant+"', 'UPATH-GATE', '用户路径冻结门禁测试集团'"),
		fmt.Sprintf(insert, "legal_entities", "id, tenant_id, code, name",
			"'"+upathLegal+"', '"+upathTenant+"', 'UPATH-LEGAL', '用户路径冻结门禁测试法人'"),
		fmt.Sprintf(insert, "organizations", "id, tenant_id, legal_entity_id, org_type, code, name",
			"'"+upathOrg+"', '"+upathTenant+"', '"+upathLegal+"', 'company', 'UPATH-ORG', '用户路径冻结门禁测试公司'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+upathActorUser+"', '"+upathTenant+"', '"+upathActorEmployeeNo+"', '用户路径门禁发起成员'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+upathOperatorUser+"', '"+upathTenant+"', '"+upathOperatorEmployeeNo+"', '用户路径门禁操作管理员'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+upathTargetUser+"', '"+upathTenant+"', '"+upathTargetEmployeeNo+"', '用户路径门禁会话目标'"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+upathActorMembership+"', '"+upathTenant+"', '"+upathActorUser+"', '"+upathOrg+"', '"+upathCreatedAt+"', true"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+upathOperatorMembership+"', '"+upathTenant+"', '"+upathOperatorUser+"', '"+upathOrg+"', '"+upathCreatedAt+"', true"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+upathTargetMembership+"', '"+upathTenant+"', '"+upathTargetUser+"', '"+upathOrg+"', '"+upathCreatedAt+"', true"),
		fmt.Sprintf(insert, "admin_grants", "id, tenant_id, membership_id, membership_organization_id, role, effective_from",
			"'"+upathActorGrant+"', '"+upathTenant+"', '"+upathActorMembership+"', '"+upathOrg+"', 'group_admin', '"+upathCreatedAt+"'"),
		fmt.Sprintf(insert, "admin_grants", "id, tenant_id, membership_id, membership_organization_id, role, effective_from",
			"'"+upathOperatorGrant+"', '"+upathTenant+"', '"+upathOperatorMembership+"', '"+upathOrg+"', 'group_admin', '"+upathCreatedAt+"'"),
	}
	for _, statement := range stmts {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// upathIssue signs a token for one specific person. tchainIssue hardcodes the
// token-chain administrator's employee number and display name, so it cannot be
// reused for the other two identities.
func upathIssue(t *testing.T, signer *localauthtoken.Signer, userID, employeeNo, displayName string) string {
	t.Helper()
	token, _, err := signer.Issue(context.Background(), localauth.AuthenticatedIdentity{
		TenantID:         upathTenant,
		UserID:           userID,
		GlobalEmployeeNo: employeeNo,
		DisplayName:      displayName,
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

type upathFixture struct {
	conn          *pgx.Conn
	handler       http.Handler
	actorToken    string
	operatorToken string
}

// upathSetup mirrors the production assembly in cmd/im-api: the administration
// layer is built first so it owns /api/v1/admin/*, then the conversation layer is
// wrapped around it. Both layers share one authenticator and one database
// connection, and policystore.Service gets a fixed clock so the decision's
// effective-time check is deterministic while the token layer keeps anchoring
// issuance to wall time.
func upathSetup(t *testing.T) upathFixture {
	t.Helper()
	conn := upathConn(t)
	upathSeed(t, conn)
	key := tchainRSAKey(t)
	authenticator, err := localauthtoken.NewAuthenticator(tchainConfig(), map[string]*rsa.PublicKey{
		upathKid: &key.PublicKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	signer := tchainSigner(t, tchainConfig(), key, upathKid)
	adminService := access.Service{
		DB:  conn,
		Now: func() time.Time { return upathNow },
	}
	base, err := httpserver.HandlerWithAdmin(conn, authenticator, adminService)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpserver.HandlerWithConversations(base, authenticator, policystore.Service{
		DB:  conn,
		Now: func() time.Time { return upathNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return upathFixture{
		conn:          conn,
		handler:       handler,
		actorToken:    upathIssue(t, signer, upathActorUser, upathActorEmployeeNo, "用户路径门禁发起成员"),
		operatorToken: upathIssue(t, signer, upathOperatorUser, upathOperatorEmployeeNo, "用户路径门禁操作管理员"),
	}
}

// upathFreeze drives the management freeze for one account through the real
// administration service, so the freeze itself is produced by production code
// rather than by a direct UPDATE.
func upathFreeze(t *testing.T, fixture upathFixture, targetUserID, status string) {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodPatch, "/api/v1/admin/users/"+targetUserID,
			fixture.operatorToken, upathOperatorMembership, `{"status":"`+status+`"}`))
	tchainStatus(t, recorder, http.StatusNoContent)
}

// upathStartConversation posts the direct-conversation start. The content type is
// set here rather than in the shared request builder because the conversation
// route parses the media type strictly, while the administration routes this
// gate shares the builder with do not inspect it.
func upathStartConversation(t *testing.T, fixture upathFixture) *httptest.ResponseRecorder {
	t.Helper()
	request := tchainRequest(http.MethodPost, "/api/v1/conversations",
		fixture.actorToken, upathActorMembership,
		`{"target_membership_id":"`+upathTargetMembership+`"}`)
	request.Header.Set("Content-Type", "application/json")
	return tchainServe(t, fixture.handler, request)
}

func upathListConversations(t *testing.T, fixture upathFixture) *httptest.ResponseRecorder {
	t.Helper()
	return tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, "/api/v1/conversations", fixture.actorToken, upathActorMembership, ""))
}

func upathConversation(t *testing.T, recorder *httptest.ResponseRecorder) upathConversationBody {
	t.Helper()
	var body upathConversationBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("conversation body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	if body.ID == "" {
		t.Fatalf("conversation response carries no id: %s", recorder.Body.String())
	}
	if body.Type != "direct" {
		t.Fatalf("conversation type = %q, want %q", body.Type, "direct")
	}
	return body
}

func upathDenyRows(t *testing.T, fixture upathFixture) []upathAuditRow {
	t.Helper()
	rows, err := fixture.conn.Query(context.Background(), `
SELECT actor_user_id::text, acting_membership_id::text, resource_type,
       COALESCE(resource_id::text, ''), reason
FROM audit_events
WHERE tenant_id = $1 AND action = $2 AND outcome = 'deny' AND reason = $3`,
		upathTenant, upathAuditAction, upathAuditDenyReason)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []upathAuditRow
	for rows.Next() {
		var row upathAuditRow
		if err := rows.Scan(&row.ActorUserID, &row.ActingMembershipID, &row.ResourceType,
			&row.ResourceID, &row.Reason); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

// TestRealDatabaseUserPathFreezeActiveActorStartsDirectConversation is the
// positive control: with both peers active and no policy rules seeded, the same
// request the later tests refuse has to succeed. Without it, a gate that refused
// everything would still look green.
func TestRealDatabaseUserPathFreezeActiveActorStartsDirectConversation(t *testing.T) {
	fixture := upathSetup(t)
	recorder := upathStartConversation(t, fixture)
	tchainStatus(t, recorder, http.StatusOK)
	body := upathConversation(t, recorder)
	if body.CrossLegal {
		t.Fatalf("same-legal-entity conversation reported cross_legal=true")
	}
}

// TestRealDatabaseUserPathFreezeBlocksActorConversationStart is the core claim:
// freezing the initiating account makes its own, still-valid token lose the
// conversation path. The refusal must be 403 invalid_identity, not 401 — the
// token is genuinely valid and genuinely unexpired, so reporting it as an
// authentication failure would hide the fact that authorization stopped working.
func TestRealDatabaseUserPathFreezeBlocksActorConversationStart(t *testing.T) {
	fixture := upathSetup(t)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusOK)

	upathFreeze(t, fixture, upathActorUser, access.UserStatusFrozen)

	recorder := upathStartConversation(t, fixture)
	tchainStatus(t, recorder, http.StatusForbidden)
	tchainErrorCode(t, recorder, "invalid_identity")
}

// TestRealDatabaseUserPathFreezeBlocksActorConversationList pins the same
// enforcement on the read side: a frozen account cannot enumerate its
// conversations even though its token still verifies.
func TestRealDatabaseUserPathFreezeBlocksActorConversationList(t *testing.T) {
	fixture := upathSetup(t)
	tchainStatus(t, upathListConversations(t, fixture), http.StatusOK)

	upathFreeze(t, fixture, upathActorUser, access.UserStatusFrozen)

	recorder := upathListConversations(t, fixture)
	tchainStatus(t, recorder, http.StatusForbidden)
	tchainErrorCode(t, recorder, "invalid_identity")
}

// TestRealDatabaseUserPathFreezeOfTargetHidesConversation checks that freezing is
// scoped to the frozen account alone. The actor here is still active, so freezing
// the peer must not turn the actor's own request into an identity failure; the
// peer simply becomes unreachable, which the contract reports as 404 rather than
// 403. An implementation that refused the whole call site with 403 on any
// inactive identity would pass the previous tests and fail this one.
func TestRealDatabaseUserPathFreezeOfTargetHidesConversation(t *testing.T) {
	fixture := upathSetup(t)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusOK)

	upathFreeze(t, fixture, upathTargetUser, access.UserStatusFrozen)

	recorder := upathStartConversation(t, fixture)
	tchainStatus(t, recorder, http.StatusNotFound)
	tchainErrorCode(t, recorder, "not_found")
}

// TestRealDatabaseUserPathFreezeDeniesConversationStartInAudit pins invariant 1 on
// this path: the refusal is itself a business decision, so it leaves exactly one
// audit row naming the frozen account, with no conversation attached (the request
// never got as far as creating one). Filtering on action, outcome and reason is
// what makes "exactly one" meaningful — the positive control earlier in the same
// test writes an allow row of the same action.
func TestRealDatabaseUserPathFreezeDeniesConversationStartInAudit(t *testing.T) {
	fixture := upathSetup(t)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusOK)

	upathFreeze(t, fixture, upathActorUser, access.UserStatusFrozen)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusForbidden)

	rows := upathDenyRows(t, fixture)
	if len(rows) != 1 {
		t.Fatalf("deny audit rows = %d, want exactly 1", len(rows))
	}
	row := rows[0]
	if row.ActorUserID != upathActorUser {
		t.Fatalf("audit actor_user_id = %q, want the frozen account %q", row.ActorUserID, upathActorUser)
	}
	if row.ActingMembershipID != upathActorMembership {
		t.Fatalf("audit acting_membership_id = %q, want %q", row.ActingMembershipID, upathActorMembership)
	}
	if row.ResourceType != "conversation" {
		t.Fatalf("audit resource_type = %q, want %q", row.ResourceType, "conversation")
	}
	if row.ResourceID != "" {
		t.Fatalf("audit resource_id = %q, want NULL for a refused start", row.ResourceID)
	}
	if row.Reason != upathAuditDenyReason {
		t.Fatalf("audit reason = %q, want %q", row.Reason, upathAuditDenyReason)
	}
}

// TestRealDatabaseUserPathFreezeRestoreReopensConversationStart proves the freeze
// is a reversible state and not a sticky one: restoring the account through the
// management surface makes the identical request succeed again with no further
// change to code, rows or tokens.
func TestRealDatabaseUserPathFreezeRestoreReopensConversationStart(t *testing.T) {
	fixture := upathSetup(t)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusOK)

	upathFreeze(t, fixture, upathActorUser, access.UserStatusFrozen)
	tchainStatus(t, upathStartConversation(t, fixture), http.StatusForbidden)

	upathFreeze(t, fixture, upathActorUser, access.UserStatusActive)

	tchainStatus(t, upathStartConversation(t, fixture), http.StatusOK)
	upathConversation(t, upathStartConversation(t, fixture))
}
