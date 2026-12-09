package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/access"
)

// directoryHandler installs only the admin layer, so every directory assertion
// below runs against the real router rather than a hand-built one.
func directoryHandler(t *testing.T, service adminStub) http.Handler {
	t.Helper()
	handler, err := HandlerWithAdmin(nil, authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

const (
	directoryOrgID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	directoryDeptID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	directoryGrant  = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

func TestAdminDirectoryRouteRequiresDependencies(t *testing.T) {
	if _, err := HandlerWithAdmin(nil, authFunc(verified), nil); err == nil {
		t.Fatal("missing admin service accepted")
	}
	// Without the admin layer installed the namespace stays unregistered.
	plain := Handler(nil)
	for _, path := range []string{"/api/v1/admin/directory/organizations",
		"/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments",
		"/api/v1/admin/directory/memberships/" + actingID + "/grants"} {
		res := httptest.NewRecorder()
		plain.ServeHTTP(res, adminRequest(http.MethodGet, path))
		if res.Code != http.StatusNotFound {
			t.Fatalf("uninstalled layer exposed %s: %d", path, res.Code)
		}
	}
}

func TestAdminDirectoryRoutesRequireVerifiedIdentityAndActingMembership(t *testing.T) {
	service := testAdmin()
	service.listOrgs = func(context.Context, access.TrustedIdentity) ([]access.ManagedOrganization, bool, error) {
		t.Fatal("service reached without a verified identity")
		return nil, false, nil
	}
	handler := directoryHandler(t, service)
	cases := []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/api/v1/admin/directory/organizations", http.StatusUnauthorized, ""},
		{http.MethodGet, "/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments", http.StatusUnauthorized, ""},
		{http.MethodGet, "/api/v1/admin/directory/memberships/" + actingID + "/grants", http.StatusUnauthorized, ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Acting-Membership-ID", actingID)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s: got %d want %d", tc.path, res.Code, tc.status)
		}
	}
	noMembership := httptest.NewRequest(http.MethodGet, "/api/v1/admin/directory/organizations", nil)
	noMembership.Header.Set("Authorization", "Bearer verified-token")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, noMembership)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_acting_membership"`) {
		t.Fatalf("missing acting membership: %d %s", res.Code, res.Body.String())
	}
}

func TestAdminDirectoryMethodNotAllowed(t *testing.T) {
	handler := directoryHandler(t, testAdmin())
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for _, path := range []string{"/api/v1/admin/directory/organizations",
			"/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments",
			"/api/v1/admin/directory/memberships/" + actingID + "/grants"} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, adminRequest(method, path))
			if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodGet {
				t.Fatalf("%s %s: got %d allow=%q want 405 GET", method, path, res.Code, res.Header().Get("Allow"))
			}
		}
	}
}

func TestAdminDirectoryRejectsUnclaimedPaths(t *testing.T) {
	handler := directoryHandler(t, testAdmin())
	for _, path := range []string{
		"/api/v1/admin/directory",
		"/api/v1/admin/directory/",
		"/api/v1/admin/directory/bogus",
		"/api/v1/admin/directory/organizations/",
		"/api/v1/admin/directory/organizations/not-a-uuid/departments",
		"/api/v1/admin/directory/organizations/" + directoryOrgID,
		"/api/v1/admin/directory/organizations/" + directoryOrgID + "/department",
		"/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments/extra",
		"/api/v1/admin/directory/memberships/not-a-uuid/grants",
		"/api/v1/admin/directory/memberships/" + actingID,
		"/api/v1/admin/directory/memberships/" + actingID + "/grant",
		"/api/v1/admin/directory/memberships/" + actingID + "/grants/extra",
		"/api/v1/admin/directory/users/" + targetUserID + "/grants",
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodGet, path))
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"not_found"`) {
			t.Fatalf("path %q: got %d %s want 404 not_found", path, res.Code, res.Body.String())
		}
	}
}

func TestAdminDirectoryReadsRejectQueryAndBody(t *testing.T) {
	handler := directoryHandler(t, testAdmin())
	for _, path := range []string{
		"/api/v1/admin/directory/organizations?limit=1",
		"/api/v1/admin/directory/organizations?",
		"/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments?status=active",
		"/api/v1/admin/directory/memberships/" + actingID + "/grants?membership_id=" + actingID,
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, adminRequest(http.MethodGet, path))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_query"`) {
			t.Fatalf("query on %q: got %d %s want 400 invalid_query", path, res.Code, res.Body.String())
		}
	}
}

func TestAdminDirectoryOrganizationsProjectsFields(t *testing.T) {
	var seen access.TrustedIdentity
	service := testAdmin()
	service.listOrgs = func(_ context.Context, id access.TrustedIdentity) ([]access.ManagedOrganization, bool, error) {
		seen = id
		return []access.ManagedOrganization{
			{ID: directoryOrgID, Code: "HQ", Name: "总部", OrgType: "headquarters", Status: "active"},
			{ID: directoryDeptID, Code: "BR", Name: "分支", OrgType: "branch", Status: "active", ParentID: directoryOrgID},
		}, false, nil
	}
	res := httptest.NewRecorder()
	directoryHandler(t, service).ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/directory/organizations"))
	if res.Code != http.StatusOK {
		t.Fatalf("status %d %s", res.Code, res.Body.String())
	}
	if seen != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
		t.Fatalf("service received identity %+v", seen)
	}
	body := res.Body.String()
	for _, want := range []string{`"organizations":[`, `"id":"` + directoryOrgID + `"`, `"code":"HQ"`,
		`"name":"总部"`, `"org_type":"headquarters"`, `"parent_id":"` + directoryOrgID + `"`, `"truncated":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response lacks %s: %s", want, body)
		}
	}
	// An organization without a parent must not emit an empty parent_id key.
	if strings.Count(body, `"parent_id"`) != 1 {
		t.Fatalf("expected exactly one parent_id, got: %s", body)
	}
}

func TestAdminDirectoryOrganizationsRendersEmptyAsArray(t *testing.T) {
	service := testAdmin()
	service.listOrgs = func(context.Context, access.TrustedIdentity) ([]access.ManagedOrganization, bool, error) {
		return nil, false, nil
	}
	res := httptest.NewRecorder()
	directoryHandler(t, service).ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/directory/organizations"))
	body := res.Body.String()
	if res.Code != http.StatusOK || !strings.Contains(body, `"organizations":[]`) || strings.Contains(body, `"organizations":null`) {
		t.Fatalf("empty directory not rendered as an array: %d %s", res.Code, body)
	}
}

func TestAdminDirectoryDepartmentsForwardsOrganizationID(t *testing.T) {
	var seenOrg string
	service := testAdmin()
	service.listDepartments = func(_ context.Context, _ access.TrustedIdentity, organizationID string) ([]access.ManagedDepartment, bool, error) {
		seenOrg = organizationID
		return []access.ManagedDepartment{{ID: directoryDeptID, Code: "RD", Name: "研发部", Status: "active"}}, true, nil
	}
	res := httptest.NewRecorder()
	directoryHandler(t, service).ServeHTTP(res,
		adminRequest(http.MethodGet, "/api/v1/admin/directory/organizations/"+directoryOrgID+"/departments"))
	if res.Code != http.StatusOK {
		t.Fatalf("status %d %s", res.Code, res.Body.String())
	}
	if seenOrg != directoryOrgID {
		t.Fatalf("service received organization %q", seenOrg)
	}
	body := res.Body.String()
	for _, want := range []string{`"departments":[`, `"code":"RD"`, `"name":"研发部"`, `"truncated":true`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response lacks %s: %s", want, body)
		}
	}
}

func TestAdminDirectoryGrantsForwardsMembershipID(t *testing.T) {
	var seenMembership string
	effective := time.Date(2026, 10, 2, 11, 0, 0, 0, time.UTC)
	service := testAdmin()
	service.listGrants = func(_ context.Context, _ access.TrustedIdentity, membershipID string) ([]access.AdminGrantView, bool, error) {
		seenMembership = membershipID
		return []access.AdminGrantView{{
			ID: directoryGrant, MembershipID: actingID, MembershipOrgID: tenantID,
			Role: "group_admin", Status: "revoked",
			EffectiveFrom: effective, EffectiveTo: &effective,
		}}, false, nil
	}
	res := httptest.NewRecorder()
	directoryHandler(t, service).ServeHTTP(res,
		adminRequest(http.MethodGet, "/api/v1/admin/directory/memberships/"+actingID+"/grants"))
	if res.Code != http.StatusOK {
		t.Fatalf("status %d %s", res.Code, res.Body.String())
	}
	if seenMembership != actingID {
		t.Fatalf("service received membership %q", seenMembership)
	}
	body := res.Body.String()
	for _, want := range []string{`"grants":[`, `"id":"` + directoryGrant + `"`, `"role":"group_admin"`,
		`"status":"revoked"`, `"effective_from":"2026-10-02T11:00:00Z`, `"effective_to":"2026-10-02T11:00:00Z`,
		`"truncated":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response lacks %s: %s", want, body)
		}
	}
	// group_admin carries no scope, so scope_organization_id must be omitted.
	if strings.Contains(body, "scope_organization_id") {
		t.Fatalf("group_admin grant reported a scope: %s", body)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Fatalf("a zero time leaked into the response: %s", body)
	}
}

func TestAdminDirectoryMapsServiceErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"not found", access.ErrNotFound, http.StatusNotFound, "not_found"},
		{"invalid identity", access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{"audit unavailable", access.ErrAuditUnavailable, http.StatusServiceUnavailable, "unavailable"},
		{"driver failure", errors.New("connection reset by peer"), http.StatusServiceUnavailable, "unavailable"},
	}
	paths := []string{
		"/api/v1/admin/directory/organizations",
		"/api/v1/admin/directory/organizations/" + directoryOrgID + "/departments",
		"/api/v1/admin/directory/memberships/" + actingID + "/grants",
	}
	for _, tc := range cases {
		for _, path := range paths {
			service := testAdmin()
			service.listOrgs = func(context.Context, access.TrustedIdentity) ([]access.ManagedOrganization, bool, error) {
				return nil, false, tc.err
			}
			service.listDepartments = func(context.Context, access.TrustedIdentity, string) ([]access.ManagedDepartment, bool, error) {
				return nil, false, tc.err
			}
			service.listGrants = func(context.Context, access.TrustedIdentity, string) ([]access.AdminGrantView, bool, error) {
				return nil, false, tc.err
			}
			res := httptest.NewRecorder()
			directoryHandler(t, service).ServeHTTP(res, adminRequest(http.MethodGet, path))
			if res.Code != tc.status || !strings.Contains(res.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("%s / %s: got %d %s want %d %s", tc.name, path, res.Code, res.Body.String(), tc.status, tc.code)
			}
		}
	}
}

func TestAdminPersonReportsLifecycleStatus(t *testing.T) {
	service := testAdmin()
	service.get = func(context.Context, access.TrustedIdentity, string) (access.Person, error) {
		return access.Person{ID: targetUserID, DisplayName: "离职同事", Status: "departed",
			Memberships: []access.Membership{{ID: targetMemID, OrganizationID: tenantID, OrganizationName: "总部"}}}, nil
	}
	res := httptest.NewRecorder()
	directoryHandler(t, service).ServeHTTP(res, adminRequest(http.MethodGet, "/api/v1/admin/users/"+targetUserID))
	if res.Code != http.StatusOK {
		t.Fatalf("status %d %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	// A departed user keeps their membership rows: the console must be able to
	// show what the account still holds while reporting that it cannot sign in.
	if !strings.Contains(body, `"status":"departed"`) || !strings.Contains(body, `"display_name":"离职同事"`) ||
		!strings.Contains(body, `"id":"`+targetMemID+`"`) {
		t.Fatalf("person response lost the status or the memberships: %s", body)
	}
}
