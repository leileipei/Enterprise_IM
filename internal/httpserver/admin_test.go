package httpserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/access"
)

const (
	tenantID       = "11111111-1111-4111-8111-111111111111"
	actorID        = "22222222-2222-4222-8222-222222222222"
	actingID       = "33333333-3333-4333-8333-333333333333"
	targetUserID   = "44444444-4444-4444-8444-444444444444"
	targetMemID    = "55555555-5555-4555-8555-555555555555"
	assignedMemID  = "77777777-7777-4777-8777-777777777777"
	assignedDeptID = "99999999-9999-4999-8999-999999999999"
)

type authFunc func(context.Context, string) (VerifiedIdentity, error)

func (f authFunc) Authenticate(ctx context.Context, token string) (VerifiedIdentity, error) {
	return f(ctx, token)
}

type adminStub struct {
	get               func(context.Context, access.TrustedIdentity, string) (access.Person, error)
	end               func(context.Context, access.TrustedIdentity, string) error
	assign            func(context.Context, access.TrustedIdentity, access.AssignMembershipRequest) (string, error)
	assignDepartment  func(context.Context, access.TrustedIdentity, access.AssignDepartmentRequest) (string, error)
	endDepartment     func(context.Context, access.TrustedIdentity, string) error
	createDepartment  func(context.Context, access.TrustedIdentity, access.CreateDepartmentRequest) (string, error)
	disableDepartment func(context.Context, access.TrustedIdentity, string) error
	enableDepartment  func(context.Context, access.TrustedIdentity, string) error
	search            func(context.Context, access.TrustedIdentity, string, int) (access.SearchPage, error)
	createUser        func(context.Context, access.TrustedIdentity, access.CreateUserRequest) (string, error)
	setPassword       func(context.Context, access.TrustedIdentity, string, string) error
	disableCredential func(context.Context, access.TrustedIdentity, string) error
	setStatus         func(context.Context, access.TrustedIdentity, string, string) error
	grantRole         func(context.Context, access.TrustedIdentity, access.GrantAdminRoleRequest) (string, error)
	revokeRole        func(context.Context, access.TrustedIdentity, string) error
	bindIdentity      func(context.Context, access.TrustedIdentity, access.BindExternalIdentityRequest) error
	disableIdentity   func(context.Context, access.TrustedIdentity, string, string, string) error
	enableIdentity    func(context.Context, access.TrustedIdentity, string, string, string) error
	listIdentities    func(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error)
	listOrgs          func(context.Context, access.TrustedIdentity) ([]access.ManagedOrganization, bool, error)
	listDepartments   func(context.Context, access.TrustedIdentity, string) ([]access.ManagedDepartment, bool, error)
	listGrants        func(context.Context, access.TrustedIdentity, string) ([]access.AdminGrantView, bool, error)
}

func (s adminStub) ListManagedOrganizations(ctx context.Context, id access.TrustedIdentity) ([]access.ManagedOrganization, bool, error) {
	return s.listOrgs(ctx, id)
}

func (s adminStub) ListManagedDepartments(ctx context.Context, id access.TrustedIdentity, organizationID string) ([]access.ManagedDepartment, bool, error) {
	return s.listDepartments(ctx, id, organizationID)
}

func (s adminStub) ListMembershipAdminGrants(ctx context.Context, id access.TrustedIdentity, membershipID string) ([]access.AdminGrantView, bool, error) {
	return s.listGrants(ctx, id, membershipID)
}

func (s adminStub) GetManagedPerson(ctx context.Context, id access.TrustedIdentity, target string) (access.Person, error) {
	return s.get(ctx, id, target)
}

func (s adminStub) EndMembership(ctx context.Context, id access.TrustedIdentity, target string) error {
	return s.end(ctx, id, target)
}

func (s adminStub) AssignMembership(ctx context.Context, id access.TrustedIdentity, req access.AssignMembershipRequest) (string, error) {
	return s.assign(ctx, id, req)
}

func (s adminStub) AssignDepartment(ctx context.Context, id access.TrustedIdentity, req access.AssignDepartmentRequest) (string, error) {
	return s.assignDepartment(ctx, id, req)
}

func (s adminStub) EndDepartmentAssignment(ctx context.Context, id access.TrustedIdentity, target string) error {
	return s.endDepartment(ctx, id, target)
}

func (s adminStub) CreateDepartment(ctx context.Context, id access.TrustedIdentity, req access.CreateDepartmentRequest) (string, error) {
	return s.createDepartment(ctx, id, req)
}

func (s adminStub) DisableDepartment(ctx context.Context, id access.TrustedIdentity, target string) error {
	return s.disableDepartment(ctx, id, target)
}

func (s adminStub) EnableDepartment(ctx context.Context, id access.TrustedIdentity, target string) error {
	return s.enableDepartment(ctx, id, target)
}

func (s adminStub) SearchManagedPeople(ctx context.Context, id access.TrustedIdentity, query string, limit int) (access.SearchPage, error) {
	return s.search(ctx, id, query, limit)
}

func (s adminStub) CreateUser(ctx context.Context, id access.TrustedIdentity, req access.CreateUserRequest) (string, error) {
	return s.createUser(ctx, id, req)
}

func (s adminStub) SetUserPassword(ctx context.Context, id access.TrustedIdentity, target, password string) error {
	return s.setPassword(ctx, id, target, password)
}

func (s adminStub) DisableUserCredential(ctx context.Context, id access.TrustedIdentity, target string) error {
	return s.disableCredential(ctx, id, target)
}

func (s adminStub) SetUserStatus(ctx context.Context, id access.TrustedIdentity, target, status string) error {
	return s.setStatus(ctx, id, target, status)
}

func (s adminStub) GrantAdminRole(ctx context.Context, id access.TrustedIdentity, req access.GrantAdminRoleRequest) (string, error) {
	return s.grantRole(ctx, id, req)
}

func (s adminStub) RevokeAdminRole(ctx context.Context, id access.TrustedIdentity, grantID string) error {
	return s.revokeRole(ctx, id, grantID)
}

func (s adminStub) BindExternalIdentity(ctx context.Context, id access.TrustedIdentity, req access.BindExternalIdentityRequest) error {
	return s.bindIdentity(ctx, id, req)
}

func (s adminStub) DisableExternalIdentity(ctx context.Context, id access.TrustedIdentity, target, issuer, subject string) error {
	return s.disableIdentity(ctx, id, target, issuer, subject)
}

func (s adminStub) EnableExternalIdentity(ctx context.Context, id access.TrustedIdentity, target, issuer, subject string) error {
	return s.enableIdentity(ctx, id, target, issuer, subject)
}

func (s adminStub) ListExternalIdentities(ctx context.Context, id access.TrustedIdentity, target string) ([]access.ExternalIdentity, error) {
	return s.listIdentities(ctx, id, target)
}

func verified(_ context.Context, token string) (VerifiedIdentity, error) {
	if token != "verified-token" {
		return VerifiedIdentity{}, errors.New("secret verifier detail")
	}
	return VerifiedIdentity{TenantID: tenantID, UserID: actorID}, nil
}

func testAdmin() adminStub {
	return adminStub{
		get: func(context.Context, access.TrustedIdentity, string) (access.Person, error) {
			return access.Person{ID: targetUserID, DisplayName: "目标用户", Memberships: []access.Membership{{ID: targetMemID, OrganizationID: tenantID, OrganizationName: "总部", Departments: []access.Department{{ID: actingID, Name: "信息中心"}}}}}, nil
		},
		end: func(context.Context, access.TrustedIdentity, string) error { return nil },
		assign: func(context.Context, access.TrustedIdentity, access.AssignMembershipRequest) (string, error) {
			return assignedMemID, nil
		},
		assignDepartment: func(context.Context, access.TrustedIdentity, access.AssignDepartmentRequest) (string, error) {
			return assignedDeptID, nil
		},
		endDepartment: func(context.Context, access.TrustedIdentity, string) error { return nil },
		createDepartment: func(context.Context, access.TrustedIdentity, access.CreateDepartmentRequest) (string, error) {
			return assignedDeptID, nil
		},
		disableDepartment: func(context.Context, access.TrustedIdentity, string) error { return nil },
		enableDepartment:  func(context.Context, access.TrustedIdentity, string) error { return nil },
		search: func(context.Context, access.TrustedIdentity, string, int) (access.SearchPage, error) {
			return access.SearchPage{People: []access.SearchPerson{}}, nil
		},
		createUser: func(context.Context, access.TrustedIdentity, access.CreateUserRequest) (string, error) {
			return targetUserID, nil
		},
		setPassword: func(context.Context, access.TrustedIdentity, string, string) error { return nil },
		disableCredential: func(context.Context, access.TrustedIdentity, string) error {
			return nil
		},
		setStatus: func(context.Context, access.TrustedIdentity, string, string) error { return nil },
		grantRole: func(context.Context, access.TrustedIdentity, access.GrantAdminRoleRequest) (string, error) {
			return targetMemID, nil
		},
		revokeRole: func(context.Context, access.TrustedIdentity, string) error { return nil },
		bindIdentity: func(context.Context, access.TrustedIdentity, access.BindExternalIdentityRequest) error {
			return nil
		},
		disableIdentity: func(context.Context, access.TrustedIdentity, string, string, string) error {
			return nil
		},
		enableIdentity: func(context.Context, access.TrustedIdentity, string, string, string) error {
			return nil
		},
		listIdentities: func(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error) {
			return []access.ExternalIdentity{}, nil
		},
	}
}

func TestAdminSearchUsesVerifiedIdentityAndBoundedQuery(t *testing.T) {
	service := testAdmin()
	service.search = func(_ context.Context, id access.TrustedIdentity, query string, limit int) (access.SearchPage, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) || query != "双任职" || limit != 1 {
			t.Fatalf("unexpected search input: %+v %q %d", id, query, limit)
		}
		return access.SearchPage{People: []access.SearchPerson{{ID: targetUserID, EmployeeNo: "A002", DisplayName: "双任职人员"}}, HasMore: true}, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users?q=%E5%8F%8C%E4%BB%BB%E8%81%8C&limit=1"))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"employee_no":"A002"`) || !strings.Contains(res.Body.String(), `"has_more":true`) || strings.Contains(res.Body.String(), "TenantID") {
		t.Fatalf("search response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminSearchRejectsMalformedParameters(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/api/v1/admin/users", "/api/v1/admin/users?q=%20", "/api/v1/admin/users?q=a&limit=0",
		"/api/v1/admin/users?q=a&limit=51", "/api/v1/admin/users?q=a&limit=no",
		"/api/v1/admin/users?q=a&q=b", "/api/v1/admin/users?q=a&tenant_id=" + tenantID,
		"/api/v1/admin/users?q=" + strings.Repeat("a", 101), "/api/v1/admin/users?q=a%00",
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodGet, path))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_search"`) {
			t.Fatalf("invalid search %q: %d %s", path, res.Code, res.Body.String())
		}
	}
	malformed := adminRequest(http.MethodGet, "/api/v1/admin/users?q=a")
	malformed.URL.RawQuery = "q=a&limit=%ZZ"
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, malformed)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("malformed encoding accepted: %d %s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/v1/admin/users?q=a"))
	if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("wrong search method: %d %s", res.Code, res.Body.String())
	}
}

func adminRequest(method, path string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer verified-token")
	req.Header.Set("X-Acting-Membership-ID", actingID)
	return req
}

func TestAdminRoutesRequireDependencies(t *testing.T) {
	if _, err := HandlerWithAdmin(nil, nil, testAdmin()); err == nil {
		t.Fatal("missing authenticator accepted")
	}
	if _, err := HandlerWithAdmin(nil, authFunc(verified), nil); err == nil {
		t.Fatal("missing admin service accepted")
	}
	plain := Handler(nil)
	res := httptest.NewRecorder()
	plain.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID))
	if res.Code != http.StatusNotFound {
		t.Fatalf("plain handler exposed admin route: %d", res.Code)
	}
}

func TestAdminRejectsMissingMalformedAndUnverifiedTokens(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"", "Basic verified-token", "Bearer", "Bearer verified-token extra", "Bearer wrong"} {
		req := adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID)
		req.Header.Set("Authorization", header)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized || !strings.Contains(res.Body.String(), `"error_code":"unauthorized"`) || strings.Contains(res.Body.String(), "secret verifier detail") {
			t.Fatalf("header %q: %d %s", header, res.Code, res.Body.String())
		}
	}
}

func TestAdminRejectsInvalidVerifiedIdentityAndActingMembership(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(func(context.Context, string) (VerifiedIdentity, error) {
		return VerifiedIdentity{TenantID: "untrusted", UserID: actorID}, nil
	}), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID))
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("invalid identity: %d", res.Code)
	}

	handler, err = HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, membership := range []string{"", "not-a-uuid"} {
		req := adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID)
		req.Header.Set("X-Acting-Membership-ID", membership)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("membership %q: %d", membership, res.Code)
		}
	}
}

func TestAdminPersonUsesVerifiedActorAndStableResponse(t *testing.T) {
	called := false
	service := testAdmin()
	service.get = func(_ context.Context, id access.TrustedIdentity, target string) (access.Person, error) {
		called = true
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) || target != targetUserID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return access.Person{ID: targetUserID, DisplayName: "目标用户", Memberships: []access.Membership{{ID: targetMemID, OrganizationID: tenantID, OrganizationName: "总部", Departments: []access.Department{{ID: actingID, Name: "信息中心"}}}}}, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	req := adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID)
	req.Header.Set("X-Tenant-ID", "99999999-9999-4999-8999-999999999999")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if !called || res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"display_name":"目标用户"`) || !strings.Contains(res.Body.String(), `"organization_name":"总部"`) || strings.Contains(res.Body.String(), `"DisplayName"`) {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminEndMembershipUsesVerifiedActor(t *testing.T) {
	service := testAdmin()
	service.end = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != targetMemID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/memberships/"+targetMemID+":end"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminRejectsInvalidTargetsAndBody(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/api/v1/admin/users/not-a-uuid", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/memberships/not-a-uuid:end", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/memberships/" + targetMemID, "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/memberships/" + targetMemID + ":end", `{ "role": "group_admin" }`, http.StatusBadRequest},
	}
	for _, tc := range requests {
		req := adminRequest(tc.method, tc.path)
		req.Body = io.NopCloser(strings.NewReader(tc.body))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, res.Code, tc.status)
		}
	}
}

func TestAdminRejectsDuplicateIdentityHeadersAndAuthOutage(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Authorization", "X-Acting-Membership-ID"} {
		req := adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID)
		req.Header.Add(name, req.Header.Get(name))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if name == "Authorization" && res.Code != http.StatusUnauthorized {
			t.Fatalf("duplicate auth: %d", res.Code)
		}
		if name == "X-Acting-Membership-ID" && res.Code != http.StatusBadRequest {
			t.Fatalf("duplicate membership: %d", res.Code)
		}
	}
	failed, err := HandlerWithAdmin(nil, authFunc(func(context.Context, string) (VerifiedIdentity, error) {
		return VerifiedIdentity{}, errors.Join(ErrAuthUnavailable, errors.New("connection secret"))
	}), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	failed.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID))
	if res.Code != http.StatusServiceUnavailable || strings.Contains(res.Body.String(), "connection secret") {
		t.Fatalf("auth outage: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminAuthenticatesBeforeMethodAndPathDispatch(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/admin/users/" + targetUserID, "/api/v1/admin/users//" + targetUserID} {
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized || !strings.Contains(res.Body.String(), `"error_code":"unauthorized"`) || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unauthenticated %s: %d %s", path, res.Code, res.Body.String())
		}
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/v1/admin/users/"+targetUserID))
	if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != "GET, PATCH, POST" || !strings.Contains(res.Body.String(), `"error_code":"method_not_allowed"`) {
		t.Fatalf("authenticated wrong method: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminLogsRejectionsBeforeDomainService(t *testing.T) {
	var logOutput bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logOutput, nil)))
	defer slog.SetDefault(previous)
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	requests := []*http.Request{
		adminRequest(http.MethodGet, "/api/v1/admin/users/not-a-uuid"),
		adminRequest(http.MethodPost, "/api/v1/admin/memberships/"+targetMemID+":end"),
		adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID),
	}
	requests[1].Body = io.NopCloser(strings.NewReader("unexpected"))
	requests[2].Header.Del("X-Acting-Membership-ID")
	for _, req := range requests {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("request %s: %d", req.URL.Path, res.Code)
		}
	}
	for _, code := range []string{"invalid_id", "unexpected_body", "invalid_acting_membership"} {
		if !strings.Contains(logOutput.String(), `"error_code":"`+code+`"`) {
			t.Fatalf("missing rejection log for %s: %s", code, logOutput.String())
		}
	}
}

const createUserOrgID = "66666666-6666-4666-8666-666666666666"

func adminJSONRequest(method, path, body string) *http.Request {
	req := adminRequest(method, path)
	if body != "" {
		req.Body = io.NopCloser(strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func TestAdminCreateUserUsesVerifiedIdentityAndReturnsID(t *testing.T) {
	service := testAdmin()
	service.createUser = func(_ context.Context, id access.TrustedIdentity, req access.CreateUserRequest) (string, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Fatalf("wrong identity: %+v", id)
		}
		if req.OrganizationID != createUserOrgID || req.GlobalEmployeeNo != "A100" || req.DisplayName != "新同事" || req.Title != "工程师" || req.InitialPassword != "Str0ng-Passw0rd!" {
			t.Fatalf("wrong request: %+v", req)
		}
		return "77777777-7777-4777-8777-777777777777", nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"organization_id":"` + createUserOrgID + `","employee_no":"A100","display_name":"新同事","title":"工程师","initial_password":"Str0ng-Passw0rd!"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users", body))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"id":"77777777-7777-4777-8777-777777777777"`) {
		t.Fatalf("create user response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminCreateUserRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ body string }{
		{``},
		{`not json`},
		{`{"organization_id":"not-a-uuid","employee_no":"A100","display_name":"新同事"}`},
		{`{"employee_no":"A100","display_name":"新同事"}`},
	}
	for _, tc := range cases {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users", tc.body))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_request"`) {
			t.Fatalf("invalid create body %q: %d %s", tc.body, res.Code, res.Body.String())
		}
	}
}

func TestAdminCreateUserMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrPasswordTooShort, http.StatusBadRequest, "password_too_short"},
		{access.ErrEmployeeNoTaken, http.StatusConflict, "employee_no_taken"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.createUser = func(context.Context, access.TrustedIdentity, access.CreateUserRequest) (string, error) {
			return "", tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"organization_id":"` + createUserOrgID + `","employee_no":"A100","display_name":"新同事"}`
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users", body))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminSetPasswordUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.setPassword = func(_ context.Context, id access.TrustedIdentity, target, password string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != targetUserID || password != "Str0ng-Passw0rd!" {
			t.Fatalf("wrong service input: %+v %s %s", id, target, password)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"password":"Str0ng-Passw0rd!"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+"/password", body))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("set password response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminDisableCredentialUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.disableCredential = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != targetUserID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+"/credential:disable"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("disable credential response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminUserActionRoutesRejectBadPathsAndMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID + "/unknown", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID, http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/users/not-a-uuid/password", http.StatusNotFound},
		{http.MethodDelete, "/api/v1/admin/users/" + targetUserID + "/password", http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(tc.method, tc.path))
		if res.Code != tc.status {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, res.Code, tc.status)
		}
	}
}

func TestAdminSetUserStatusUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.setStatus = func(_ context.Context, id access.TrustedIdentity, target, status string) error {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) || target != targetUserID || status != "frozen" {
			t.Fatalf("wrong service input: %+v %s %s", id, target, status)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPatch, "/api/v1/admin/users/"+targetUserID, `{"status":"frozen"}`))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("set status response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminSetUserStatusRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodPatch, "/api/v1/admin/users/not-a-uuid", `{"status":"frozen"}`, http.StatusBadRequest, "invalid_id"},
		{http.MethodPatch, "/api/v1/admin/users/" + targetUserID, ``, http.StatusBadRequest, "invalid_request"},
		{http.MethodPatch, "/api/v1/admin/users/" + targetUserID, `not json`, http.StatusBadRequest, "invalid_request"},
		{http.MethodPatch, "/api/v1/admin/users/" + targetUserID + "/password", `{"status":"frozen"}`, http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(tc.method, tc.path, tc.body))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("%s %s %q: %d %s", tc.method, tc.path, tc.body, res.Code, res.Body.String())
		}
	}
}

func TestAdminSetUserStatusMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.setStatus = func(context.Context, access.TrustedIdentity, string, string) error {
			return tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPatch, "/api/v1/admin/users/"+targetUserID, `{"status":"frozen"}`))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

const grantID = "88888888-8888-4888-8888-888888888888"

func TestAdminGrantRoleUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.grantRole = func(_ context.Context, id access.TrustedIdentity, req access.GrantAdminRoleRequest) (string, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Fatalf("wrong identity: %+v", id)
		}
		if req.MembershipID != targetMemID || req.Role != "organization_admin" || req.ScopeOrganizationID != createUserOrgID {
			t.Fatalf("wrong request: %+v", req)
		}
		return grantID, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"membership_id":"` + targetMemID + `","role":"organization_admin","scope_organization_id":"` + createUserOrgID + `"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/grants", body))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"id":"`+grantID+`"`) {
		t.Fatalf("grant response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminGrantRoleRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `not json`} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/grants", body))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_request"`) {
			t.Fatalf("invalid grant body %q: %d %s", body, res.Code, res.Body.String())
		}
	}
}

func TestAdminGrantRoleMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.grantRole = func(context.Context, access.TrustedIdentity, access.GrantAdminRoleRequest) (string, error) {
			return "", tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"membership_id":"` + targetMemID + `","role":"group_admin"}`
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/grants", body))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminRevokeGrantUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.revokeRole = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != grantID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/grants/"+grantID+":revoke"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("revoke response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminRevokeGrantRejectsBadPathsAndMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/admin/grants/" + grantID, "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/grants/not-a-uuid:revoke", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/grants/" + grantID + ":revoke", `{}`, http.StatusBadRequest},
		{http.MethodGet, "/api/v1/admin/grants/" + grantID + ":revoke", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v1/admin/grants", "", http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		req := adminRequest(tc.method, tc.path)
		if tc.body != "" {
			req.Body = io.NopCloser(strings.NewReader(tc.body))
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, res.Code, tc.status)
		}
	}
}

func TestAdminAssignMembershipUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.assign = func(_ context.Context, id access.TrustedIdentity, req access.AssignMembershipRequest) (string, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Fatalf("wrong identity: %+v", id)
		}
		if req.UserID != targetUserID || req.OrganizationID != createUserOrgID || req.Title != "兼职" || req.EffectiveTo == nil {
			t.Fatalf("wrong request: %+v", req)
		}
		return assignedMemID, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"user_id":"` + targetUserID + `","organization_id":"` + createUserOrgID + `","title":"兼职","effective_to":"2027-01-01T00:00:00Z"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/memberships", body))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"id":"`+assignedMemID+`"`) {
		t.Fatalf("assign response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminAssignMembershipRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `not json`} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/memberships", body))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_request"`) {
			t.Fatalf("invalid assign body %q: %d %s", body, res.Code, res.Body.String())
		}
	}
}

func TestAdminAssignMembershipMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.assign = func(context.Context, access.TrustedIdentity, access.AssignMembershipRequest) (string, error) {
			return "", tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"user_id":"` + targetUserID + `","organization_id":"` + createUserOrgID + `"}`
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/memberships", body))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminAssignMembershipRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/memberships"))
		if res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/admin/memberships: got %d want 405", method, res.Code)
		}
	}
}

func TestAdminAssignDepartmentUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.assignDepartment = func(_ context.Context, id access.TrustedIdentity, req access.AssignDepartmentRequest) (string, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Fatalf("wrong identity: %+v", id)
		}
		if req.MembershipID != targetMemID || req.DepartmentID != actingID || req.EffectiveTo == nil {
			t.Fatalf("wrong request: %+v", req)
		}
		return assignedDeptID, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"membership_id":"` + targetMemID + `","department_id":"` + actingID + `","effective_to":"2027-01-01T00:00:00Z"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/departments", body))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"id":"`+assignedDeptID+`"`) {
		t.Fatalf("assign department response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminAssignDepartmentRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `not json`} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/departments", body))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_request"`) {
			t.Fatalf("invalid assign department body %q: %d %s", body, res.Code, res.Body.String())
		}
	}
}

func TestAdminAssignDepartmentMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.assignDepartment = func(context.Context, access.TrustedIdentity, access.AssignDepartmentRequest) (string, error) {
			return "", tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"membership_id":"` + targetMemID + `","department_id":"` + actingID + `"}`
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/departments", body))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminAssignDepartmentRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/departments"))
		if res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/admin/departments: got %d want 405", method, res.Code)
		}
	}
}

func TestAdminEndDepartmentAssignmentUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.endDepartment = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != assignedDeptID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":end"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminEndDepartmentAssignmentRejectsInvalidTargetsAndBody(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/admin/departments/not-a-uuid:end", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID, "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":end", `{ "department_id": "` + actingID + `" }`, http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":end/extra", "", http.StatusNotFound},
	}
	for _, tc := range requests {
		req := adminRequest(tc.method, tc.path)
		req.Body = io.NopCloser(strings.NewReader(tc.body))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, res.Code, tc.status)
		}
	}
}

func TestAdminEndDepartmentAssignmentMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
		{errors.Join(access.ErrAuditUnavailable, errors.New("password=secret")), http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.endDepartment = func(context.Context, access.TrustedIdentity, string) error {
			return tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":end"))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) || strings.Contains(res.Body.String(), "password=secret") {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminEndDepartmentAssignmentRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/departments/"+assignedDeptID+":end"))
		if res.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/v1/admin/departments/...:end: got %d want 405", method, res.Code)
		}
	}
}

func TestAdminErrorMappingHidesDetails(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
		{errors.Join(access.ErrAuditUnavailable, errors.New("password=secret")), http.StatusServiceUnavailable, "unavailable"},
		{errors.New("password=secret"), http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.get = func(context.Context, access.TrustedIdentity, string) (access.Person, error) {
			return access.Person{}, tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) || strings.Contains(res.Body.String(), "password=secret") {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminCreateDepartmentUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.createDepartment = func(_ context.Context, id access.TrustedIdentity, req access.CreateDepartmentRequest) (string, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Fatalf("wrong identity: %+v", id)
		}
		if req.OrganizationID != targetMemID || req.Code != "rd" || req.Name != "研发部" || req.ParentID != actingID {
			t.Fatalf("wrong request: %+v", req)
		}
		return assignedDeptID, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"code":"rd","name":"研发部","parent_id":"` + actingID + `"}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/organizations/"+targetMemID+"/departments", body))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"id":"`+assignedDeptID+`"`) {
		t.Fatalf("create department response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminCreateDepartmentAcceptsRootDepartment(t *testing.T) {
	service := testAdmin()
	var sawParent string
	service.createDepartment = func(_ context.Context, _ access.TrustedIdentity, req access.CreateDepartmentRequest) (string, error) {
		sawParent = req.ParentID
		return assignedDeptID, nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/organizations/"+targetMemID+"/departments", `{"code":"rd","name":"研发部"}`))
	if res.Code != http.StatusCreated || sawParent != "" {
		t.Fatalf("root department response: %d parent=%q body=%s", res.Code, sawParent, res.Body.String())
	}
}

func TestAdminCreateDepartmentRejectsInvalidRequest(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `not json`, `{"code":"rd","parent_id":"not-a-uuid"}`} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/organizations/"+targetMemID+"/departments", body))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"error_code":"invalid_request"`) {
			t.Fatalf("invalid create department body %q: %d %s", body, res.Code, res.Body.String())
		}
	}
}

func TestAdminCreateDepartmentMapsServiceErrors(t *testing.T) {
	cases := []struct {
		serviceError error
		status       int
		code         string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrDepartmentCodeTaken, http.StatusConflict, "department_code_taken"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.createDepartment = func(context.Context, access.TrustedIdentity, access.CreateDepartmentRequest) (string, error) {
			return "", tc.serviceError
		}
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/organizations/"+targetMemID+"/departments", `{"code":"rd","name":"研发部"}`))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("error %v: %d %s", tc.serviceError, res.Code, res.Body.String())
		}
	}
}

func TestAdminCreateDepartmentRejectsBadPaths(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/api/v1/admin/organizations", http.StatusNotFound, "not_found"},
		{"/api/v1/admin/organizations/", http.StatusNotFound, "not_found"},
		// Same shape as /users/{id}/{action}: a bad id in a two-segment dispatch is an unknown route.
		{"/api/v1/admin/organizations/not-a-uuid/departments", http.StatusNotFound, "not_found"},
		{"/api/v1/admin/organizations/" + targetMemID, http.StatusNotFound, "not_found"},
		{"/api/v1/admin/organizations/" + targetMemID + "/departments/extra", http.StatusNotFound, "not_found"},
		{"/api/v1/admin/organizations/" + targetMemID + "/department", http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, tc.path, `{"code":"rd","name":"研发部"}`))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("path %q: got %d %s want %d %s", tc.path, res.Code, res.Body.String(), tc.status, tc.code)
		}
	}
}

func TestAdminCreateDepartmentRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/organizations/"+targetMemID+"/departments"))
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s create department: got %d allow=%q want 405 POST", method, res.Code, res.Header().Get("Allow"))
		}
	}
}

func TestAdminDisableDepartmentUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.disableDepartment = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != assignedDeptID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":disable"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing no-store: %q", res.Header().Get("Cache-Control"))
	}
}

func TestAdminDisableDepartmentRejectsInvalidTargetsAndBody(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/admin/departments/not-a-uuid:disable", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID, "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":retire", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":disable:extra", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":disable/extra", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":disable", `{}`, http.StatusBadRequest},
	}
	for _, req := range requests {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(req.method, req.path, req.body))
		if res.Code != req.status {
			t.Fatalf("%s %s: got %d %s want %d", req.method, req.path, res.Code, res.Body.String(), req.status)
		}
	}
}

func TestAdminDisableDepartmentMapsServiceErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
		{errors.New("database down"), http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.disableDepartment = func(context.Context, access.TrustedIdentity, string) error { return tc.err }
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":disable"))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("%v: got %d %s want %d %s", tc.err, res.Code, res.Body.String(), tc.status, tc.code)
		}
		if strings.Contains(res.Body.String(), "database down") {
			t.Fatal("internal error detail leaked")
		}
	}
}

func TestAdminDisableDepartmentRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/departments/"+assignedDeptID+":disable"))
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s disable: got %d allow=%q want 405 POST", method, res.Code, res.Header().Get("Allow"))
		}
	}
}

func TestAdminEnableDepartmentUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.enableDepartment = func(_ context.Context, id access.TrustedIdentity, target string) error {
		if id.TenantID != tenantID || id.UserID != actorID || id.ActingMembershipID != actingID || target != assignedDeptID {
			t.Fatalf("wrong service input: %+v %s", id, target)
		}
		return nil
	}
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":enable"))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminEnableDepartmentRejectsInvalidTargetsAndBody(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/v1/admin/departments/not-a-uuid:enable", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID, "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":restore", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":enable/extra", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/departments/" + assignedDeptID + ":enable", `{}`, http.StatusBadRequest},
	}
	for _, req := range requests {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(req.method, req.path, req.body))
		if res.Code != req.status {
			t.Fatalf("%s %s: got %d %s want %d", req.method, req.path, res.Code, res.Body.String(), req.status)
		}
	}
}

func TestAdminEnableDepartmentMapsServiceErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
		{errors.New("database down"), http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.enableDepartment = func(context.Context, access.TrustedIdentity, string) error { return tc.err }
		handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
		if err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodPost, "/api/v1/admin/departments/"+assignedDeptID+":enable"))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Fatalf("%v: got %d %s want %d %s", tc.err, res.Code, res.Body.String(), tc.status, tc.code)
		}
		if strings.Contains(res.Body.String(), "database down") {
			t.Fatal("internal error detail leaked")
		}
	}
}

func TestAdminEnableDepartmentRejectsBadMethods(t *testing.T) {
	handler, err := HandlerWithAdmin(nil, authFunc(verified), testAdmin())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(method, "/api/v1/admin/departments/"+assignedDeptID+":enable"))
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("%s enable: got %d allow=%q want 405 POST", method, res.Code, res.Header().Get("Allow"))
		}
	}
}

func identityAdminHandler(t *testing.T, service AdminService) http.Handler {
	t.Helper()
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestAdminBindIdentityUsesVerifiedIdentity(t *testing.T) {
	service := testAdmin()
	service.bindIdentity = func(_ context.Context, id access.TrustedIdentity, req access.BindExternalIdentityRequest) error {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Errorf("wrong identity: %+v", id)
		}
		if req.UserID != targetUserID || req.Issuer != "https://idp.example.test/corp" || req.Subject != "subj-1" {
			t.Errorf("wrong request: %+v", req)
		}
		return nil
	}
	handler := identityAdminHandler(t, service)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+"/identities",
		`{"issuer":"https://idp.example.test/corp","subject":"subj-1"}`))
	if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
		t.Errorf("wrong response: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminIdentityStatusActionsUseVerifiedIdentity(t *testing.T) {
	body := `{"issuer":"https://idp.example.test/corp","subject":"subj-1"}`
	for _, tc := range []struct {
		action string
		enable bool
	}{
		{"identity:disable", false},
		{"identity:enable", true},
	} {
		seen := 0
		service := testAdmin()
		check := func(_ context.Context, id access.TrustedIdentity, target, issuer, subject string) error {
			seen++
			if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
				t.Errorf("%s wrong identity: %+v", tc.action, id)
			}
			if target != targetUserID || issuer != "https://idp.example.test/corp" || subject != "subj-1" {
				t.Errorf("%s wrong triple: %s %s %s", tc.action, target, issuer, subject)
			}
			return nil
		}
		if tc.enable {
			service.enableIdentity = check
		} else {
			service.disableIdentity = check
		}
		handler := identityAdminHandler(t, service)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+"/"+tc.action, body))
		if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
			t.Errorf("%s wrong response: %d %s", tc.action, res.Code, res.Body.String())
		}
		if seen != 1 {
			t.Errorf("%s called %d times", tc.action, seen)
		}
	}
}

func TestAdminListIdentitiesReturnsBindings(t *testing.T) {
	service := testAdmin()
	created := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	service.listIdentities = func(_ context.Context, id access.TrustedIdentity, target string) ([]access.ExternalIdentity, error) {
		if id != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
			t.Errorf("wrong identity: %+v", id)
		}
		if target != targetUserID {
			t.Errorf("wrong target: %s", target)
		}
		return []access.ExternalIdentity{
			{Issuer: "https://idp.example.test/corp", Subject: "subj-1", Status: "active", CreatedAt: created},
			{Issuer: "https://local.example.test", Subject: "subj-2", Status: "disabled", CreatedAt: created},
		}, nil
	}
	handler := identityAdminHandler(t, service)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID+"/identities"))
	if res.Code != http.StatusOK {
		t.Fatalf("wrong status: %d %s", res.Code, res.Body.String())
	}
	for _, want := range []string{`"identities"`, "https://idp.example.test/corp", "subj-1", "active",
		"https://local.example.test", "subj-2", "disabled", `"created_at":"2026-12-09T08:30:00Z"`} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("body missing %s: %s", want, res.Body.String())
		}
	}

	empty := testAdmin()
	empty.listIdentities = func(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error) {
		return []access.ExternalIdentity{}, nil
	}
	emptyRes := httptest.NewRecorder()
	identityAdminHandler(t, empty).ServeHTTP(emptyRes, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID+"/identities"))
	if emptyRes.Code != http.StatusOK || !strings.Contains(emptyRes.Body.String(), `"identities":[]`) {
		t.Errorf("empty list not serialized as array: %d %s", emptyRes.Code, emptyRes.Body.String())
	}
}

func TestAdminIdentityRoutesRejectBadPathsAndMethods(t *testing.T) {
	cases := []struct {
		method string
		path   string
		body   string
		status int
	}{
		{http.MethodGet, "/api/v1/admin/users/not-a-uuid/identities", "", http.StatusBadRequest},
		{http.MethodGet, "/api/v1/admin/users/" + targetUserID + "/unknown", "", http.StatusNotFound},
		{http.MethodGet, "/api/v1/admin/users/" + targetUserID + "/identities/extra", "", http.StatusNotFound},
		{http.MethodDelete, "/api/v1/admin/users/" + targetUserID + "/identities", "", http.StatusMethodNotAllowed},
		{http.MethodPut, "/api/v1/admin/users/" + targetUserID + "/identities", "", http.StatusMethodNotAllowed},
		{http.MethodPatch, "/api/v1/admin/users/" + targetUserID + "/identities", "", http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/users/not-a-uuid/identities", `{"issuer":"a","subject":"b"}`, http.StatusNotFound},
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID + "/identities", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID + "/identity:disable", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID + "/identity:enable", "", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/admin/users/" + targetUserID + "/identities", `not json`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		service := testAdmin()
		service.bindIdentity = func(context.Context, access.TrustedIdentity, access.BindExternalIdentityRequest) error {
			t.Errorf("bind must not run for %s %s", tc.method, tc.path)
			return nil
		}
		service.listIdentities = func(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error) {
			t.Errorf("list must not run for %s %s", tc.method, tc.path)
			return nil, nil
		}
		res := httptest.NewRecorder()
		identityAdminHandler(t, service).ServeHTTP(res, adminJSONRequest(tc.method, tc.path, tc.body))
		if res.Code != tc.status {
			t.Errorf("%s %s: want %d, got %d %s", tc.method, tc.path, tc.status, res.Code, res.Body.String())
		}
	}
	res := httptest.NewRecorder()
	identityAdminHandler(t, testAdmin()).ServeHTTP(res, adminRequest(http.MethodDelete, "/api/v1/admin/users/"+targetUserID+"/identities"))
	if res.Header().Get("Allow") != "GET, PATCH, POST" {
		t.Errorf("wrong Allow header: %s", res.Header().Get("Allow"))
	}
}

func TestAdminIdentityRoutesMapServiceErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{access.ErrIdentitySubjectTaken, http.StatusConflict, "subject_taken"},
		{access.ErrConflict, http.StatusConflict, "conflict"},
		{access.ErrNotFound, http.StatusNotFound, "not_found"},
		{access.ErrInvalidRequest, http.StatusBadRequest, "invalid_request"},
		{access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
	}
	for _, tc := range cases {
		for _, action := range []struct {
			path string
			body string
			stub func(*adminStub, error)
		}{
			{"/identities", `{"issuer":"a","subject":"b"}`, func(s *adminStub, err error) {
				s.bindIdentity = func(context.Context, access.TrustedIdentity, access.BindExternalIdentityRequest) error { return err }
			}},
			{"/identity:disable", `{"issuer":"a","subject":"b"}`, func(s *adminStub, err error) {
				s.disableIdentity = func(context.Context, access.TrustedIdentity, string, string, string) error { return err }
			}},
			{"/identity:enable", `{"issuer":"a","subject":"b"}`, func(s *adminStub, err error) {
				s.enableIdentity = func(context.Context, access.TrustedIdentity, string, string, string) error { return err }
			}},
		} {
			service := testAdmin()
			action.stub(&service, tc.err)
			res := httptest.NewRecorder()
			identityAdminHandler(t, service).ServeHTTP(res, adminJSONRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+action.path, action.body))
			if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
				t.Errorf("%s with %v: want %d %s, got %d %s", action.path, tc.err, tc.status, tc.code, res.Code, res.Body.String())
			}
		}
		service := testAdmin()
		service.listIdentities = func(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error) {
			return nil, tc.err
		}
		res := httptest.NewRecorder()
		identityAdminHandler(t, service).ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID+"/identities"))
		if res.Code != tc.status || !strings.Contains(res.Body.String(), `"error_code":"`+tc.code+`"`) {
			t.Errorf("list with %v: want %d %s, got %d %s", tc.err, tc.status, tc.code, res.Code, res.Body.String())
		}
	}
}
