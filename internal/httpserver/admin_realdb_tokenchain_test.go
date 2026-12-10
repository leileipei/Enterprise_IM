package httpserver_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

// These tests drive the management routes with genuinely issued RS256 tokens
// instead of a stubbed authenticator, so the whole chain is exercised: signing,
// bearer parsing, kid key-ring resolution, claim validation, and the database
// authorization decision. admin_realdb_test.go covers the same routes with a
// substituted identity; this file deliberately repeats its fixture rather than
// sharing it, because localauthtoken imports httpserver and an in-package test
// could not import it back without an import cycle. Every identity, organization
// and person below is fictional, and the gate stays closed unless
// IM_TEST_DATABASE_URL names a database.
const (
	tchainTenant           = "00000000-0000-4000-8000-000000000401"
	tchainLegal            = "00000000-0000-4000-8000-000000000411"
	tchainOrg              = "00000000-0000-4000-8000-000000000421"
	tchainAdminUser        = "00000000-0000-4000-8000-000000000441"
	tchainPlainUser        = "00000000-0000-4000-8000-000000000442"
	tchainAdminMembership  = "00000000-0000-4000-8000-000000000451"
	tchainPlainMembership  = "00000000-0000-4000-8000-000000000452"
	tchainGrant            = "00000000-0000-4000-8000-000000000461"
	tchainIssuer           = "https://im.invalid/local"
	tchainAudience         = "enterprise-im-native"
	tchainKid              = "tchain-key-2026"
	tchainForeignIssuer    = "https://im.invalid/other"
	tchainForeignAudience  = "enterprise-im-other"
	tchainUnknownKid       = "tchain-key-outside-ring"
	tchainCreatedAt        = "2020-01-01T00:00:00Z"
	tchainInitialPassword  = "TchainGate-2026"
	tchainCreatedEmployee  = "TCHAIN-C001"
	tchainCreatedName      = "真库令牌链路新建成员"
	tchainAdminEmployeeNo  = "TCHAIN-A001"
	tchainPlainEmployeeNo  = "TCHAIN-A002"
	tchainAuditAction      = "user_create"
	tchainAuditReasonAllow = "scope_granted"
)

var tchainNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type tchainSearchPerson struct {
	ID          string `json:"id"`
	EmployeeNo  string `json:"employee_no"`
	DisplayName string `json:"display_name"`
}

type tchainSearchPage struct {
	People  []tchainSearchPerson `json:"people"`
	HasMore bool                 `json:"has_more"`
}

type tchainErrorBody struct {
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

type tchainSelfContext struct {
	TenantID         string `json:"tenant_id"`
	UserID           string `json:"user_id"`
	DisplayName      string `json:"display_name"`
	GlobalEmployeeNo string `json:"global_employee_no"`
}

type tchainAuditRow struct {
	ActorUserID        string
	ActingMembershipID string
	ResourceType       string
	ResourceID         string
	Reason             string
}

// tchainConn connects to the configured database and gives this test a private
// schema holding its own copy of the migrations, so it never shares state with
// the in-package gate or with a concurrently running test.
func tchainConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("IM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set IM_TEST_DATABASE_URL to run the real-token management gate")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("im_httpadmin_tokenchain_%d", time.Now().UnixNano())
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
		"../../db/migrations/000027_user_credentials.up.sql",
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

func tchainSeed(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	const insert = `INSERT INTO %s (%s) VALUES (%s)`
	stmts := []string{
		fmt.Sprintf(insert, "tenants", "id, code, name",
			"'"+tchainTenant+"', 'TCHAIN-GATE', '真库令牌链路测试集团'"),
		fmt.Sprintf(insert, "legal_entities", "id, tenant_id, code, name",
			"'"+tchainLegal+"', '"+tchainTenant+"', 'TCHAIN-LEGAL', '真库令牌链路测试法人'"),
		fmt.Sprintf(insert, "organizations", "id, tenant_id, legal_entity_id, org_type, code, name",
			"'"+tchainOrg+"', '"+tchainTenant+"', '"+tchainLegal+"', 'company', 'TCHAIN-ORG', '真库令牌链路测试公司'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+tchainAdminUser+"', '"+tchainTenant+"', '"+tchainAdminEmployeeNo+"', '真库令牌链路管理员'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+tchainPlainUser+"', '"+tchainTenant+"', '"+tchainPlainEmployeeNo+"', '真库令牌链路普通成员'"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+tchainAdminMembership+"', '"+tchainTenant+"', '"+tchainAdminUser+"', '"+tchainOrg+"', '"+tchainCreatedAt+"', true"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+tchainPlainMembership+"', '"+tchainTenant+"', '"+tchainPlainUser+"', '"+tchainOrg+"', '"+tchainCreatedAt+"', true"),
		fmt.Sprintf(insert, "admin_grants", "id, tenant_id, membership_id, membership_organization_id, role, effective_from",
			"'"+tchainGrant+"', '"+tchainTenant+"', '"+tchainAdminMembership+"', '"+tchainOrg+"', 'group_admin', '"+tchainCreatedAt+"'"),
	}
	for _, statement := range stmts {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func tchainRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// tchainConfig leaves Now unset so issuance is anchored to wall time, which is
// what the verifier uses when it checks the expiry claim.
func tchainConfig() localauthtoken.Config {
	return localauthtoken.Config{
		Issuer:   tchainIssuer,
		Audience: tchainAudience,
		TTL:      time.Hour,
	}
}

func tchainSigner(t *testing.T, config localauthtoken.Config, key *rsa.PrivateKey, kid string) *localauthtoken.Signer {
	t.Helper()
	signer, err := localauthtoken.NewSigner(config, key, kid)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func tchainIssue(t *testing.T, signer *localauthtoken.Signer, userID string) string {
	t.Helper()
	token, _, err := signer.Issue(context.Background(), localauth.AuthenticatedIdentity{
		TenantID:         tchainTenant,
		UserID:           userID,
		GlobalEmployeeNo: tchainAdminEmployeeNo,
		DisplayName:      "真库令牌链路管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

type tchainFixture struct {
	conn       *pgx.Conn
	handler    http.Handler
	signer     *localauthtoken.Signer
	key        *rsa.PrivateKey
	adminToken string
}

// tchainSetup wires the real token layer over the real access and self-context
// services. Nothing is stubbed: the handler authenticates with
// localauthtoken.Authenticator and authorizes with access.Service against the
// seeded rows.
func tchainSetup(t *testing.T) tchainFixture {
	t.Helper()
	conn := tchainConn(t)
	tchainSeed(t, conn)
	key := tchainRSAKey(t)
	authenticator, err := localauthtoken.NewAuthenticator(tchainConfig(), map[string]*rsa.PublicKey{
		tchainKid: &key.PublicKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	signer := tchainSigner(t, tchainConfig(), key, tchainKid)
	adminService := access.Service{
		DB:  conn,
		Now: func() time.Time { return tchainNow },
	}
	base, err := httpserver.HandlerWithAdmin(conn, authenticator, adminService)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpserver.HandlerWithSelfContext(base, authenticator, policystore.Service{DB: conn})
	if err != nil {
		t.Fatal(err)
	}
	return tchainFixture{
		conn:       conn,
		handler:    handler,
		signer:     signer,
		key:        key,
		adminToken: tchainIssue(t, signer, tchainAdminUser),
	}
}

func tchainRequest(method, path, token, membershipID, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if membershipID != "" {
		request.Header.Set("X-Acting-Membership-ID", membershipID)
	}
	return request
}

func tchainServe(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func tchainAdminRequest(method, path, token, body string) *http.Request {
	return tchainRequest(method, path, token, tchainAdminMembership, body)
}

func tchainStatus(t *testing.T, recorder *httptest.ResponseRecorder, want int) {
	t.Helper()
	if recorder.Code != want {
		t.Fatalf("status = %d, want %d (body %s)", recorder.Code, want, recorder.Body.String())
	}
}

func tchainErrorCode(t *testing.T, recorder *httptest.ResponseRecorder, want string) {
	t.Helper()
	var body tchainErrorBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	if body.ErrorCode != want {
		t.Fatalf("error_code = %q, want %q", body.ErrorCode, want)
	}
}

func tchainSearch(t *testing.T, fixture tchainFixture, token, query string) tchainSearchPage {
	t.Helper()
	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q="+query, token, ""))
	tchainStatus(t, recorder, http.StatusOK)
	var page tchainSearchPage
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("search body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	return page
}

func tchainHasEmployeeNo(page tchainSearchPage, employeeNo string) bool {
	for _, person := range page.People {
		if person.EmployeeNo == employeeNo {
			return true
		}
	}
	return false
}

// tchainTamperSignature flips one bit in the middle of the signature segment and
// re-encodes it, so the result stays a structurally valid JWT whose signature is
// simply not the one the signer produced.
func tchainTamperSignature(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("issued token is not a compact JWT: %d segments", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("signature segment is not base64url: %v", err)
	}
	signature[len(signature)/2] ^= 0x01
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	return strings.Join(parts, ".")
}

func TestAdminRealDatabaseTokenChainAcceptsIssuedToken(t *testing.T) {
	fixture := tchainSetup(t)

	page := tchainSearch(t, fixture, fixture.adminToken, "TCHAIN")

	if page.HasMore {
		t.Fatal("has_more = true, want false for two seeded people")
	}
	if !tchainHasEmployeeNo(page, tchainAdminEmployeeNo) || !tchainHasEmployeeNo(page, tchainPlainEmployeeNo) {
		t.Fatalf("seeded people missing from search: %+v", page.People)
	}
}

func TestAdminRealDatabaseTokenChainRejectsMissingTokenWithChallenge(t *testing.T) {
	fixture := tchainSetup(t)

	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", "", tchainAdminMembership, ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
	if challenge := recorder.Header().Get("WWW-Authenticate"); challenge != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", challenge)
	}
	if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cacheControl)
	}
}

func TestAdminRealDatabaseTokenChainRejectsForeignIssuer(t *testing.T) {
	fixture := tchainSetup(t)
	config := tchainConfig()
	config.Issuer = tchainForeignIssuer
	token := tchainIssue(t, tchainSigner(t, config, fixture.key, tchainKid), tchainAdminUser)

	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", token, ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
}

func TestAdminRealDatabaseTokenChainRejectsForeignAudience(t *testing.T) {
	fixture := tchainSetup(t)
	config := tchainConfig()
	config.Audience = tchainForeignAudience
	token := tchainIssue(t, tchainSigner(t, config, fixture.key, tchainKid), tchainAdminUser)

	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", token, ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
}

func TestAdminRealDatabaseTokenChainRejectsKeyOutsideRing(t *testing.T) {
	fixture := tchainSetup(t)

	// Case 1: signed by the trusted key but labelled with a kid the ring does not
	// hold, so key resolution must fail before any signature check.
	unknownKidToken := tchainIssue(t,
		tchainSigner(t, tchainConfig(), fixture.key, tchainUnknownKid), tchainAdminUser)
	// Case 2: labelled with a trusted kid but signed by a key outside the ring, so
	// the ring key cannot verify the signature.
	foreignToken := tchainIssue(t,
		tchainSigner(t, tchainConfig(), tchainRSAKey(t), tchainKid), tchainAdminUser)

	for name, token := range map[string]string{"unknown_kid": unknownKidToken, "foreign_key": foreignToken} {
		name, token := name, token
		t.Run(name, func(t *testing.T) {
			recorder := tchainServe(t, fixture.handler,
				tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", token, ""))
			tchainStatus(t, recorder, http.StatusUnauthorized)
			tchainErrorCode(t, recorder, "unauthorized")
		})
	}
}

func TestAdminRealDatabaseTokenChainRejectsTamperedSignature(t *testing.T) {
	fixture := tchainSetup(t)

	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", tchainTamperSignature(t, fixture.adminToken), ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
}

func TestAdminRealDatabaseTokenChainRejectsExpiredToken(t *testing.T) {
	fixture := tchainSetup(t)
	// The verifier reads the expiry against wall time, so an expired token is
	// produced by anchoring issuance two hours in the past with a one-hour TTL.
	config := tchainConfig()
	config.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	token := tchainIssue(t, tchainSigner(t, config, fixture.key, tchainKid), tchainAdminUser)

	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", token, ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
}

// tchainNoExpiryClaims mirrors the local claim set minus the expiry, so a
// correctly signed token that never expires can be built for the gate.
type tchainNoExpiryClaims struct {
	jwt.RegisteredClaims
	TenantID string `json:"tenant_id"`
}

func tchainIssueWithoutExpiry(t *testing.T, fixture tchainFixture) string {
	t.Helper()
	config := tchainConfig()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, tchainNoExpiryClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:   config.Issuer,
			Subject:  tchainAdminUser,
			Audience: jwt.ClaimStrings{config.Audience},
			IssuedAt: jwt.NewNumericDate(tchainNow.Truncate(time.Second)),
			ID:       "tchain-no-expiry",
		},
		TenantID: tchainTenant,
	})
	token.Header["kid"] = tchainKid
	signed, err := token.SignedString(fixture.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// TestAdminRealDatabaseTokenChainRejectsTokenWithoutExpiry pins the required-expiry
// rule on its own: a correctly signed, otherwise well-formed token that never
// expires must not be accepted. A validator that only inspects exp when the claim
// happens to be present would let this token through, which is why the expired-token
// assertion above does not cover it.
func TestAdminRealDatabaseTokenChainRejectsTokenWithoutExpiry(t *testing.T) {
	fixture := tchainSetup(t)

	recorder := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN",
			tchainIssueWithoutExpiry(t, fixture), ""))

	tchainStatus(t, recorder, http.StatusUnauthorized)
	tchainErrorCode(t, recorder, "unauthorized")
}

func TestAdminRealDatabaseTokenChainHidesAdminSurfaceFromUngantedMember(t *testing.T) {
	fixture := tchainSetup(t)
	token := tchainIssue(t, fixture.signer, tchainPlainUser)

	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, "/api/v1/admin/users?q=TCHAIN", token, tchainPlainMembership, ""))

	tchainStatus(t, recorder, http.StatusNotFound)
	tchainErrorCode(t, recorder, "not_found")
}

func TestAdminRealDatabaseTokenChainReturnsSelfContext(t *testing.T) {
	fixture := tchainSetup(t)

	recorder := tchainServe(t, fixture.handler,
		tchainRequest(http.MethodGet, "/api/v1/me", fixture.adminToken, "", ""))

	tchainStatus(t, recorder, http.StatusOK)
	var self tchainSelfContext
	if err := json.Unmarshal(recorder.Body.Bytes(), &self); err != nil {
		t.Fatalf("self context body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	if self.TenantID != tchainTenant || self.UserID != tchainAdminUser {
		t.Fatalf("self identity = %q/%q, want %q/%q", self.TenantID, self.UserID, tchainTenant, tchainAdminUser)
	}
	if self.GlobalEmployeeNo != tchainAdminEmployeeNo {
		t.Fatalf("global_employee_no = %q, want %q", self.GlobalEmployeeNo, tchainAdminEmployeeNo)
	}
}

func TestAdminRealDatabaseTokenChainRecordsRealActorInAudit(t *testing.T) {
	fixture := tchainSetup(t)
	body := `{"organization_id":"` + tchainOrg + `","employee_no":"` + tchainCreatedEmployee +
		`","display_name":"` + tchainCreatedName + `","initial_password":"` + tchainInitialPassword + `"}`

	created := tchainServe(t, fixture.handler,
		tchainAdminRequest(http.MethodPost, "/api/v1/admin/users", fixture.adminToken, body))

	tchainStatus(t, created, http.StatusCreated)
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatalf("create body is not readable JSON: %v (%s)", err, created.Body.String())
	}
	if payload.ID == "" {
		t.Fatal("create response carries no user id")
	}

	var row tchainAuditRow
	err := fixture.conn.QueryRow(context.Background(), `
SELECT actor_user_id::text, acting_membership_id::text, resource_type, resource_id::text, reason
FROM audit_events
WHERE tenant_id = $1 AND action = $2 AND outcome = 'allow'
ORDER BY occurred_at DESC
LIMIT 1`, tchainTenant, tchainAuditAction).Scan(
		&row.ActorUserID, &row.ActingMembershipID, &row.ResourceType, &row.ResourceID, &row.Reason)
	if err != nil {
		t.Fatalf("no allow audit row for %q: %v", tchainAuditAction, err)
	}
	if row.ActorUserID != tchainAdminUser {
		t.Fatalf("actor_user_id = %q, want the token subject %q", row.ActorUserID, tchainAdminUser)
	}
	if row.ActingMembershipID != tchainAdminMembership {
		t.Fatalf("acting_membership_id = %q, want %q", row.ActingMembershipID, tchainAdminMembership)
	}
	if row.ResourceType != "user" {
		t.Fatalf("resource_type = %q, want user", row.ResourceType)
	}
	if row.ResourceID != payload.ID {
		t.Fatalf("resource_id = %q, want the created user id %q", row.ResourceID, payload.ID)
	}
	if row.Reason != tchainAuditReasonAllow {
		t.Fatalf("reason = %q, want %q", row.Reason, tchainAuditReasonAllow)
	}
}
