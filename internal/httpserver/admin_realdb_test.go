package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

// These tests drive the management routes against a real PostgreSQL database.
// Every identity, organization and person below is fictional. The gate stays
// closed unless IM_TEST_DATABASE_URL names a database, so the default test run
// neither needs nor touches one.
const (
	realdbTenant            = "00000000-0000-4000-8000-000000000301"
	realdbLegal             = "00000000-0000-4000-8000-000000000311"
	realdbOrg               = "00000000-0000-4000-8000-000000000321"
	realdbActorUser         = "00000000-0000-4000-8000-000000000341"
	realdbPlainUser         = "00000000-0000-4000-8000-000000000342"
	realdbActorMembership   = "00000000-0000-4000-8000-000000000351"
	realdbPlainMembership   = "00000000-0000-4000-8000-000000000352"
	realdbGrant             = "00000000-0000-4000-8000-000000000361"
	realdbUnknownMembership = "00000000-0000-4000-8000-000000000371"
	realdbUnknownOrg        = "00000000-0000-4000-8000-000000000381"

	realdbToken     = "realdb-management-token"
	realdbCreatedAt = "2020-01-01T00:00:00Z"
)

var realdbNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type realdbSearchPerson struct {
	ID          string `json:"id"`
	EmployeeNo  string `json:"employee_no"`
	DisplayName string `json:"display_name"`
}

type realdbSearchPage struct {
	People  []realdbSearchPerson `json:"people"`
	HasMore bool                 `json:"has_more"`
}

type realdbErrorBody struct {
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

type realdbSelfContext struct {
	TenantID         string `json:"tenant_id"`
	UserID           string `json:"user_id"`
	DisplayName      string `json:"display_name"`
	GlobalEmployeeNo string `json:"global_employee_no"`
}

// realdbConn connects to the configured database and gives this test a private
// schema holding its own copy of the migrations, so tests never share state.
func realdbConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("IM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set IM_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("im_httpadmin_%d", time.Now().UnixNano())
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

// realdbHandler wires the real access and self-context services over the same
// connection. Only authentication is faked: the token maps to a fixed identity
// and nothing else is stubbed, so every assertion below is decided by the
// database rows.
func realdbHandler(t *testing.T, conn *pgx.Conn) http.Handler {
	t.Helper()
	authenticator := authFunc(func(context.Context, string) (VerifiedIdentity, error) {
		return VerifiedIdentity{
			TenantID:  realdbTenant,
			UserID:    realdbActorUser,
			ExpiresAt: realdbNow.Add(time.Hour),
		}, nil
	})
	adminService := access.Service{
		DB:  conn,
		Now: func() time.Time { return realdbNow },
	}
	base, err := HandlerWithAdmin(conn, authenticator, adminService)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := HandlerWithSelfContext(base, authenticator, policystore.Service{DB: conn})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func realdbSeed(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	const insert = `INSERT INTO %s (%s) VALUES (%s)`
	stmts := []string{
		fmt.Sprintf(insert, "tenants", "id, code, name",
			"'"+realdbTenant+"', 'REALDB-GATE', '真库门禁测试集团'"),
		fmt.Sprintf(insert, "legal_entities", "id, tenant_id, code, name",
			"'"+realdbLegal+"', '"+realdbTenant+"', 'REALDB-LEGAL', '真库门禁测试法人'"),
		fmt.Sprintf(insert, "organizations", "id, tenant_id, legal_entity_id, org_type, code, name",
			"'"+realdbOrg+"', '"+realdbTenant+"', '"+realdbLegal+"', 'company', 'REALDB-ORG', '真库门禁测试公司'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+realdbActorUser+"', '"+realdbTenant+"', 'REALDB-A001', '真库门禁管理员'"),
		fmt.Sprintf(insert, "users", "id, tenant_id, global_employee_no, display_name",
			"'"+realdbPlainUser+"', '"+realdbTenant+"', 'REALDB-A002', '真库门禁普通成员'"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+realdbActorMembership+"', '"+realdbTenant+"', '"+realdbActorUser+"', '"+realdbOrg+"', '"+realdbCreatedAt+"', true"),
		fmt.Sprintf(insert, "user_organizations", "id, tenant_id, user_id, organization_id, effective_from, is_primary",
			"'"+realdbPlainMembership+"', '"+realdbTenant+"', '"+realdbPlainUser+"', '"+realdbOrg+"', '"+realdbCreatedAt+"', true"),
		fmt.Sprintf(insert, "admin_grants", "id, tenant_id, membership_id, membership_organization_id, role, effective_from",
			"'"+realdbGrant+"', '"+realdbTenant+"', '"+realdbActorMembership+"', '"+realdbOrg+"', 'group_admin', '"+realdbCreatedAt+"'"),
	}
	for _, statement := range stmts {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

type realdbFixture struct {
	conn    *pgx.Conn
	handler http.Handler
}

func realdbSetup(t *testing.T) realdbFixture {
	t.Helper()
	conn := realdbConn(t)
	realdbSeed(t, conn)
	return realdbFixture{conn: conn, handler: realdbHandler(t, conn)}
}

func realdbRequest(method, path, token, membershipID, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if membershipID != "" {
		request.Header.Set("X-Acting-Membership-ID", membershipID)
	}
	return request
}

func realdbServe(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func realdbAdminRequest(method, path, body string) *http.Request {
	return realdbRequest(method, path, realdbToken, realdbActorMembership, body)
}

func realdbStatus(t *testing.T, recorder *httptest.ResponseRecorder, want int) {
	t.Helper()
	if recorder.Code != want {
		t.Fatalf("status = %d, want %d (body %s)", recorder.Code, want, recorder.Body.String())
	}
}

func realdbErrorCode(t *testing.T, recorder *httptest.ResponseRecorder, want string) {
	t.Helper()
	var body realdbErrorBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	if body.ErrorCode != want {
		t.Fatalf("error_code = %q, want %q", body.ErrorCode, want)
	}
}

func realdbSearch(t *testing.T, fixture realdbFixture, query string) realdbSearchPage {
	t.Helper()
	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodGet, "/api/v1/admin/users?q="+query, ""))
	realdbStatus(t, recorder, http.StatusOK)
	var page realdbSearchPage
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("search body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	return page
}

func realdbHasEmployeeNo(page realdbSearchPage, employeeNo string) bool {
	for _, person := range page.People {
		if person.EmployeeNo == employeeNo {
			return true
		}
	}
	return false
}

func TestAdminRealDatabaseRejectsMissingToken(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbRequest(http.MethodGet, "/api/v1/admin/users?q=REALDB", "", realdbActorMembership, ""))

	realdbStatus(t, recorder, http.StatusUnauthorized)
	realdbErrorCode(t, recorder, "unauthorized")
}

func TestAdminRealDatabaseRejectsMissingActingMembership(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbRequest(http.MethodGet, "/api/v1/admin/users?q=REALDB", realdbToken, "", ""))

	realdbStatus(t, recorder, http.StatusBadRequest)
	realdbErrorCode(t, recorder, "invalid_acting_membership")
}

func TestAdminRealDatabaseRejectsUnknownActingMembership(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodGet, "/api/v1/admin/users?q=REALDB", ""))
	recorder = realdbServe(t, fixture.handler, realdbRequest(http.MethodGet, "/api/v1/admin/users?q=REALDB", realdbToken, realdbUnknownMembership, ""))

	realdbStatus(t, recorder, http.StatusForbidden)
	realdbErrorCode(t, recorder, "invalid_identity")
}

func TestAdminRealDatabaseSearchesSeededPeople(t *testing.T) {
	fixture := realdbSetup(t)

	page := realdbSearch(t, fixture, "REALDB")

	if page.HasMore {
		t.Fatal("has_more = true, want false for two seeded people")
	}
	if !realdbHasEmployeeNo(page, "REALDB-A001") || !realdbHasEmployeeNo(page, "REALDB-A002") {
		t.Fatalf("seeded people missing from search: %+v", page.People)
	}
}

func TestAdminRealDatabaseCreatesUserThenSearchesIt(t *testing.T) {
	fixture := realdbSetup(t)
	const employeeNo = "REALDB-C001"
	body := `{"organization_id":"` + realdbOrg + `","employee_no":"` + employeeNo +
		`","display_name":"真库门禁新建成员","title":"工程师","initial_password":"RealdbGate-2026"}`

	created := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodPost, "/api/v1/admin/users", body))

	realdbStatus(t, created, http.StatusCreated)
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatalf("create body is not readable JSON: %v (%s)", err, created.Body.String())
	}
	if !validUUID(payload.ID) {
		t.Fatalf("created id %q is not a UUID", payload.ID)
	}
	if !realdbHasEmployeeNo(realdbSearch(t, fixture, employeeNo), employeeNo) {
		t.Fatal("newly created person is not searchable")
	}
	var stored string
	if err := fixture.conn.QueryRow(context.Background(),
		"SELECT display_name FROM users WHERE id = $1", payload.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "真库门禁新建成员" {
		t.Fatalf("users.display_name = %q, want the created name", stored)
	}
}

func TestAdminRealDatabaseRejectsDuplicateEmployeeNo(t *testing.T) {
	fixture := realdbSetup(t)
	body := `{"organization_id":"` + realdbOrg + `","employee_no":"REALDB-A001",` +
		`"display_name":"真库门禁重复工号","initial_password":"RealdbGate-2026"}`

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodPost, "/api/v1/admin/users", body))

	realdbStatus(t, recorder, http.StatusConflict)
	realdbErrorCode(t, recorder, "employee_no_taken")
}

func TestAdminRealDatabaseRejectsShortInitialPassword(t *testing.T) {
	fixture := realdbSetup(t)
	body := `{"organization_id":"` + realdbOrg + `","employee_no":"REALDB-C002",` +
		`"display_name":"真库门禁弱口令","initial_password":"short99"}`

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodPost, "/api/v1/admin/users", body))

	realdbStatus(t, recorder, http.StatusBadRequest)
	realdbErrorCode(t, recorder, "password_too_short")
}

func TestAdminRealDatabaseRejectsUnknownOrganization(t *testing.T) {
	fixture := realdbSetup(t)
	body := `{"organization_id":"` + realdbUnknownOrg + `","employee_no":"REALDB-C003",` +
		`"display_name":"真库门禁越界成员","initial_password":"RealdbGate-2026"}`

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodPost, "/api/v1/admin/users", body))

	realdbStatus(t, recorder, http.StatusNotFound)
	realdbErrorCode(t, recorder, "not_found")
}

func TestAdminRealDatabaseFreezesUserAndPersistsStatus(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodPatch,
		"/api/v1/admin/users/"+realdbPlainUser, `{"status":"frozen"}`))

	realdbStatus(t, recorder, http.StatusNoContent)
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var status string
	if err := fixture.conn.QueryRow(context.Background(),
		"SELECT status FROM users WHERE id = $1", realdbPlainUser).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "frozen" {
		t.Fatalf("users.status = %q, want frozen", status)
	}
}

func TestAdminRealDatabaseRejectsDeleteOnUsersCollection(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbAdminRequest(http.MethodDelete, "/api/v1/admin/users", ""))

	realdbStatus(t, recorder, http.StatusMethodNotAllowed)
	if allow := recorder.Header().Get("Allow"); allow != "GET, POST" {
		t.Fatalf("Allow = %q, want \"GET, POST\"", allow)
	}
	realdbErrorCode(t, recorder, "method_not_allowed")
}

func TestSelfContextRealDatabaseRejectsBodyOnMe(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbRequest(http.MethodGet, "/api/v1/me", realdbToken, "", `{}`))

	realdbStatus(t, recorder, http.StatusBadRequest)
	realdbErrorCode(t, recorder, "invalid_request")
}

func TestSelfContextRealDatabaseReturnsSeededIdentity(t *testing.T) {
	fixture := realdbSetup(t)

	recorder := realdbServe(t, fixture.handler, realdbRequest(http.MethodGet, "/api/v1/me", realdbToken, "", ""))

	realdbStatus(t, recorder, http.StatusOK)
	var self realdbSelfContext
	if err := json.Unmarshal(recorder.Body.Bytes(), &self); err != nil {
		t.Fatalf("self context body is not readable JSON: %v (%s)", err, recorder.Body.String())
	}
	if self.TenantID != realdbTenant || self.UserID != realdbActorUser {
		t.Fatalf("self identity = %q/%q, want %q/%q", self.TenantID, self.UserID, realdbTenant, realdbActorUser)
	}
	if self.GlobalEmployeeNo != "REALDB-A001" {
		t.Fatalf("global_employee_no = %q, want REALDB-A001", self.GlobalEmployeeNo)
	}
}