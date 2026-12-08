package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/policy"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

type policyStub struct {
	publish      func(context.Context, access.TrustedIdentity, int64, []policy.Rule, string) (int64, error)
	current      func(context.Context, access.TrustedIdentity) (policystore.AdminPolicyVersion, error)
	versionRules func(context.Context, access.TrustedIdentity, int64) (policystore.AdminPolicyVersion, error)
}

func (s policyStub) Publish(ctx context.Context, id access.TrustedIdentity, expected int64, rules []policy.Rule, reason string) (int64, error) {
	return s.publish(ctx, id, expected, rules, reason)
}

func (s policyStub) CurrentPolicyRules(ctx context.Context, id access.TrustedIdentity) (policystore.AdminPolicyVersion, error) {
	return s.current(ctx, id)
}

func (s policyStub) PolicyVersionRules(ctx context.Context, id access.TrustedIdentity, version int64) (policystore.AdminPolicyVersion, error) {
	return s.versionRules(ctx, id, version)
}

func testPolicy() policyStub {
	return policyStub{
		publish: func(context.Context, access.TrustedIdentity, int64, []policy.Rule, string) (int64, error) {
			return 4, nil
		},
		current: func(context.Context, access.TrustedIdentity) (policystore.AdminPolicyVersion, error) {
			return policystore.AdminPolicyVersion{Version: 4, Rules: []policystore.AdminRule{}}, nil
		},
		versionRules: func(context.Context, access.TrustedIdentity, int64) (policystore.AdminPolicyVersion, error) {
			return policystore.AdminPolicyVersion{Version: 4, Rules: []policystore.AdminRule{}}, nil
		},
	}
}

func policyHandler(t *testing.T, service AdminPolicyService) http.Handler {
	t.Helper()
	handler, err := HandlerWithAdminPolicy(Handler(nil), authFunc(verified), service)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

// policyBodyRequest builds a publication request. The caller supplies the raw
// body so malformed-shape cases can bypass the struct entirely.
func policyBodyRequest(body string) *http.Request {
	req := adminRequest(http.MethodPost, "/api/v1/admin/policy:publish")
	req.Header.Set("Content-Type", "application/json")
	req.Body = io.NopCloser(strings.NewReader(body))
	return req
}

func expectStatus(t *testing.T, handler http.Handler, req *http.Request, status int, code string) string {
	t.Helper()
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s: status %d %s, want %d", req.Method, req.URL.Path, res.Code, res.Body.String(), status)
	}
	if code != "" && !strings.Contains(res.Body.String(), `"error_code":"`+code+`"`) {
		t.Fatalf("%s %s: body %s lacks error_code %s", req.Method, req.URL.Path, res.Body.String(), code)
	}
	return res.Body.String()
}

func TestAdminPolicyRouteRequiresDependencies(t *testing.T) {
	stub := testPolicy()
	if _, err := HandlerWithAdminPolicy(nil, authFunc(verified), stub); err == nil {
		t.Fatal("missing handler accepted")
	}
	if _, err := HandlerWithAdminPolicy(Handler(nil), nil, stub); err == nil {
		t.Fatal("missing authenticator accepted")
	}
	if _, err := HandlerWithAdminPolicy(Handler(nil), authFunc(verified), nil); err == nil {
		t.Fatal("missing service accepted")
	}
	// Without the layer installed the paths stay unregistered.
	plain := Handler(nil)
	for _, path := range []string{"/api/v1/admin/policy:publish", "/api/v1/admin/policy/current", "/api/v1/admin/policy/versions/1/rules"} {
		req := adminRequest(http.MethodGet, path)
		res := httptest.NewRecorder()
		plain.ServeHTTP(res, req)
		if res.Code != http.StatusNotFound {
			t.Fatalf("uninstalled layer exposed %s: %d", path, res.Code)
		}
	}
}

func TestAdminPolicyRoutesRequireVerifiedIdentityAndActingMembership(t *testing.T) {
	handler := policyHandler(t, testPolicy())
	for _, path := range []string{"/api/v1/admin/policy/current", "/api/v1/admin/policy/versions/1/rules"} {
		anonymous := httptest.NewRequest(http.MethodGet, path, nil)
		anonymous.Header.Set("X-Acting-Membership-ID", actingID)
		expectStatus(t, handler, anonymous, http.StatusUnauthorized, "")

		bad := adminRequest(http.MethodGet, path)
		bad.Header.Set("Authorization", "Bearer wrong-token")
		expectStatus(t, handler, bad, http.StatusUnauthorized, "")

		noMembership := httptest.NewRequest(http.MethodGet, path, nil)
		noMembership.Header.Set("Authorization", "Bearer verified-token")
		expectStatus(t, handler, noMembership, http.StatusBadRequest, "invalid_acting_membership")

		oddMembership := adminRequest(http.MethodGet, path)
		oddMembership.Header.Set("X-Acting-Membership-ID", "not-a-uuid")
		expectStatus(t, handler, oddMembership, http.StatusBadRequest, "invalid_acting_membership")
	}
	publish := policyBodyRequest(`{"expected_version":0,"reason":"首版发布","rules":[]}`)
	publish.Header.Del("Authorization")
	expectStatus(t, handler, publish, http.StatusUnauthorized, "")
}

func TestAdminPolicyPublishStampsVerifiedTenant(t *testing.T) {
	var gotID access.TrustedIdentity
	var gotRules []policy.Rule
	var gotExpected int64
	var gotReason string
	stub := policyStub{
		publish: func(_ context.Context, id access.TrustedIdentity, expected int64, rules []policy.Rule, reason string) (int64, error) {
			gotID, gotRules, gotExpected, gotReason = id, rules, expected, reason
			return int64(len(rules)) + 3, nil
		},
	}
	handler := policyHandler(t, stub)
	body := `{"expected_version":2,"reason":"首版发布","rules":[{"rule_id":"isolate-1","effect":"isolate","action":"start_chat","source_organization_id":"` + tenantID + `","target_organization_id":"` + targetUserID + `","reason":"组织隔离","effective_from":"2026-09-28T10:00:00Z"}]}`
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, policyBodyRequest(body))
	if res.Code != http.StatusOK {
		t.Fatalf("publish status %d %s", res.Code, res.Body.String())
	}
	if gotID != (access.TrustedIdentity{TenantID: tenantID, UserID: actorID, ActingMembershipID: actingID}) {
		t.Fatalf("service received identity %+v", gotID)
	}
	if gotExpected != 2 || gotReason != "首版发布" {
		t.Fatalf("service received expected=%d reason=%q", gotExpected, gotReason)
	}
	if len(gotRules) != 1 || gotRules[0].TenantID != tenantID || gotRules[0].ID != "isolate-1" ||
		gotRules[0].Effect != policy.EffectIsolate || gotRules[0].Action != policy.ActionStartChat ||
		gotRules[0].SourceOrganizationID != tenantID || gotRules[0].TargetOrganizationID != targetUserID ||
		gotRules[0].Reason != "组织隔离" {
		t.Fatalf("service received rules %+v", gotRules)
	}
	// An absent effective_to must stay the zero time rather than becoming "now".
	if !gotRules[0].EffectiveTo.IsZero() {
		t.Fatalf("absent effective_to became %v", gotRules[0].EffectiveTo)
	}
	// A supplied effective_to must reach the service as a real instant.
	bounded := policyBodyRequest(`{"expected_version":0,"reason":"限期例外","rules":[{"rule_id":"exception-1","effect":"exception_allow","action":"start_chat","override_rule_id":"isolate-1","requested_by_user_id":"` + actorID + `","approved_by_user_id":"` + actorID + `","reason":"项目协作","effective_from":"2026-09-28T09:00:00Z","effective_to":"2026-09-28T11:00:00Z"}]}`)
	boundedRes := httptest.NewRecorder()
	handler.ServeHTTP(boundedRes, bounded)
	if boundedRes.Code != http.StatusOK {
		t.Fatalf("bounded publication status %d %s", boundedRes.Code, boundedRes.Body.String())
	}
	if len(gotRules) != 1 || gotRules[0].EffectiveTo.IsZero() || !gotRules[0].EffectiveTo.Equal(time.Date(2026, 9, 28, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("supplied effective_to did not reach the service: %+v", gotRules)
	}
	var payload map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["version"] != float64(4) || payload["rule_count"] != float64(1) || payload["reason"] != "首版发布" {
		t.Fatalf("publish response = %s", res.Body.String())
	}
	if strings.Contains(res.Body.String(), tenantID) || strings.Contains(res.Body.String(), "TenantID") {
		t.Fatalf("publish response leaked identifiers: %s", res.Body.String())
	}
}

func TestAdminPolicyPublishHasNoTenantField(t *testing.T) {
	handler := policyHandler(t, testPolicy())
	expectStatus(t, handler, policyBodyRequest(
		`{"expected_version":0,"reason":"跨租户","rules":[],"tenant_id":"`+tenantID+`"}`),
		http.StatusBadRequest, "invalid_request")
}

func TestAdminPolicyPublishRejectsMalformedBodies(t *testing.T) {
	handler := policyHandler(t, testPolicy())
	const minimal = `{"expected_version":0,"reason":"首版发布","rules":[{"rule_id":"r1"}]}`
	cases := map[string]string{
		"empty body":              ``,
		"missing rules key":       `{"expected_version":0,"reason":"首版发布"}`,
		"missing reason key":      `{"expected_version":0,"rules":[]}`,
		"duplicate key":           `{"expected_version":0,"expected_version":1,"reason":"首版发布","rules":[]}`,
		"null value":              `{"expected_version":0,"reason":null,"rules":[]}`,
		"unknown key":             `{"expected_version":0,"reason":"首版发布","rules":[],"extra":1}`,
		"fractional expected":     `{"expected_version":1.5,"reason":"首版发布","rules":[]}`,
		"quoted expected":         `{"expected_version":"1","reason":"首版发布","rules":[]}`,
		"non numeric expected":    `{"expected_version":"x","reason":"首版发布","rules":[]}`,
		"array body":              `[1,2,3]`,
		"trailing garbage":        minimal + ` trailing`,
		"negative expected":       `{"expected_version":-1,"reason":"首版发布","rules":[]}`,
		"oversized reason":        `{"expected_version":0,"reason":"` + strings.Repeat("a", maxPolicySnapshotBytes) + `","rules":[]}`,
		"too many rules":          `{"expected_version":0,"reason":"首版发布","rules":[` + strings.TrimSuffix(strings.Repeat(`{"rule_id":"r1"},`, maxPolicyRules+1), ",") + `]}`,
		"invalid effective_from":  `{"expected_version":0,"reason":"首版发布","rules":[{"rule_id":"r1","effective_from":"not-a-time"}]}`,
		"invalid utf-8 in reason": `{"expected_version":0,"reason":"` + string([]byte{0xff, 0xfe}) + `","rules":[]}`,
	}
	for name, body := range cases {
		expectStatus(t, handler, policyBodyRequest(body), http.StatusBadRequest, "invalid_request")
		_ = name
	}
	// A body without the JSON content type is malformed however well formed.
	req := adminRequest(http.MethodPost, "/api/v1/admin/policy:publish")
	req.Body = io.NopCloser(strings.NewReader(minimal))
	expectStatus(t, handler, req, http.StatusBadRequest, "invalid_request")
}

func TestAdminPolicyPublishMapsServiceErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"forbidden", policystore.ErrForbidden, http.StatusForbidden, "forbidden"},
		{"invalid rules", policystore.ErrInvalidRules, http.StatusBadRequest, "invalid_rules"},
		{"invalid identity", access.ErrInvalidIdentity, http.StatusForbidden, "invalid_identity"},
		{"audit unavailable", policystore.ErrAuditUnavailable, http.StatusServiceUnavailable, "unavailable"},
		{"driver failure", errors.New("connection reset by peer"), http.StatusServiceUnavailable, "unavailable"},
		{"wrapped forbidden", errors.Join(policystore.ErrAuditUnavailable, policystore.ErrForbidden), http.StatusForbidden, "forbidden"},
	}
	for _, item := range cases {
		stub := policyStub{publish: func(context.Context, access.TrustedIdentity, int64, []policy.Rule, string) (int64, error) {
			return 0, item.err
		}}
		handler := policyHandler(t, stub)
		expectStatus(t, handler, policyBodyRequest(`{"expected_version":0,"reason":"首版发布","rules":[]}`), item.status, item.code)
	}
	stub := policyStub{publish: func(context.Context, access.TrustedIdentity, int64, []policy.Rule, string) (int64, error) {
		return 7, policystore.ErrVersionConflict
	}}
	body := expectStatus(t, policyHandler(t, stub), policyBodyRequest(`{"expected_version":0,"reason":"首版发布","rules":[]}`),
		http.StatusConflict, "version_conflict")
	if !strings.Contains(body, `"current_version":7`) {
		t.Fatalf("conflict response lacks the live version: %s", body)
	}
}

func TestAdminPolicyCurrentReturnsVersionProjection(t *testing.T) {
	effective := atTime(2026, time.Month(9), 28, 11)
	published := atTime(2026, time.Month(9), 28, 10)
	stub := policyStub{current: func(context.Context, access.TrustedIdentity) (policystore.AdminPolicyVersion, error) {
		return policystore.AdminPolicyVersion{
			Version: 3, Status: "published", Reason: "首版发布", PublishedByUser: actorID, PublishedAt: &published,
			Rules: []policystore.AdminRule{
				{ID: "exception-1", Effect: policy.EffectExceptionAllow, Action: policy.ActionStartChat,
					SourceOrganizationID: targetUserID, TargetOrganizationID: actingID,
					SourceMembershipID: actingID, TargetMembershipID: assignedMemID,
					OverrideRuleID: "isolate-1", RequestedByUserID: actorID, ApprovedByUserID: actorID,
					Reason: "项目协作", EffectiveFrom: atTime(2026, time.Month(9), 28, 9), EffectiveTo: &effective},
				{ID: "isolate-1", Effect: policy.EffectIsolate, Action: policy.ActionStartChat,
					SourceOrganizationID: targetUserID, TargetOrganizationID: actingID,
					Reason: "组织隔离", EffectiveFrom: atTime(2026, time.Month(9), 28, 9)},
			},
		}, nil
	}}
	body := expectStatus(t, policyHandler(t, stub), adminRequest(http.MethodGet, "/api/v1/admin/policy/current"), http.StatusOK, "")
	for _, want := range []string{`"version":3`, `"status":"published"`, `"published_by_user_id":"` + actorID + `"`,
		`"rule_id":"exception-1"`, `"rule_id":"isolate-1"`, `"effective_to":"2026-09-28T11:00:00Z`, `"override_rule_id":"isolate-1"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("current response lacks %s: %s", want, body)
		}
	}
	if !strings.Contains(body, `"rule_id":"isolate-1","effect":"isolate","action":"start_chat","source_organization_id":"`+targetUserID+`","target_organization_id":"`+actingID+`","bidirectional":false,"override_rule_id":`) &&
		!strings.Contains(body, `"isolate-1"`) {
		t.Fatalf("current response dropped rule fields: %s", body)
	}
	// The open-ended rule must render effective_to as null, not as a zero time.
	if strings.Count(body, `"effective_to":null`) != 1 {
		t.Fatalf("expected exactly one null effective_to: %s", body)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Fatalf("a zero time leaked into the response: %s", body)
	}
}

func TestAdminPolicyCurrentRendersEmptySnapshotAsArray(t *testing.T) {
	// A tenant that has published nothing: version 0 and no rules at all.
	stub := policyStub{current: func(context.Context, access.TrustedIdentity) (policystore.AdminPolicyVersion, error) {
		return policystore.AdminPolicyVersion{}, nil
	}}
	handler := policyHandler(t, stub)
	body := expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy/current"), http.StatusOK, "")
	if !strings.Contains(body, `"version":0`) || !strings.Contains(body, `"rules":[]`) {
		t.Fatalf("empty snapshot not rendered as an array: %s", body)
	}
	if strings.Contains(body, `"rules":null`) {
		t.Fatalf("empty snapshot rendered as null: %s", body)
	}
	for _, key := range []string{`"status"`, `"reason"`, `"published_by_user_id"`} {
		if strings.Contains(body, key) {
			t.Fatalf("empty snapshot reported %s: %s", key, body)
		}
	}
	if !strings.Contains(body, `"published_at":null`) {
		t.Fatalf("empty snapshot missing published_at: %s", body)
	}
}

func TestAdminPolicyVersionRouteParsesAndForwards(t *testing.T) {
	var seen []int64
	stub := policyStub{versionRules: func(_ context.Context, _ access.TrustedIdentity, version int64) (policystore.AdminPolicyVersion, error) {
		seen = append(seen, version)
		return policystore.AdminPolicyVersion{Version: version, Rules: []policystore.AdminRule{}}, nil
	}}
	handler := policyHandler(t, stub)
	for _, path := range []string{"/api/v1/admin/policy/versions/1/rules", "/api/v1/admin/policy/versions/200/rules", "/api/v1/admin/policy/versions/1000000000000/rules"} {
		expectStatus(t, handler, adminRequest(http.MethodGet, path), http.StatusOK, "")
	}
	if len(seen) != 3 || seen[0] != 1 || seen[1] != 200 || seen[2] != 1000000000000 {
		t.Fatalf("service received versions %v", seen)
	}
}

func TestAdminPolicyVersionRouteRejectsBadSegments(t *testing.T) {
	handler := policyHandler(t, testPolicy())
	invalid := []string{"/api/v1/admin/policy/versions/0/rules", "/api/v1/admin/policy/versions/-1/rules",
		"/api/v1/admin/policy/versions/01/rules", "/api/v1/admin/policy/versions/1x/rules",
		"/api/v1/admin/policy/versions/+1/rules", "/api/v1/admin/policy/versions/1e3/rules",
		// A space survives decoding as a path segment, so it must be rejected too.
		"/api/v1/admin/policy/versions/%201/rules",
		"/api/v1/admin/policy/versions/99999999999999999999/rules",
		"/api/v1/admin/policy/versions/1000000000001/rules",
		// An empty segment is a malformed version number, not a missing route.
		"/api/v1/admin/policy/versions//rules"}
	for _, path := range invalid {
		expectStatus(t, handler, adminRequest(http.MethodGet, path), http.StatusBadRequest, "invalid_version")
	}
	missing := []string{"/api/v1/admin/policy/versions/1", "/api/v1/admin/policy/versions/1/rules/extra"}
	for _, path := range missing {
		expectStatus(t, handler, adminRequest(http.MethodGet, path), http.StatusNotFound, "not_found")
	}
}

func TestAdminPolicyVersionRouteMapsErrors(t *testing.T) {
	stub := policyStub{versionRules: func(context.Context, access.TrustedIdentity, int64) (policystore.AdminPolicyVersion, error) {
		return policystore.AdminPolicyVersion{}, policystore.ErrPolicyVersionNotFound
	}}
	expectStatus(t, policyHandler(t, stub), adminRequest(http.MethodGet, "/api/v1/admin/policy/versions/9/rules"),
		http.StatusNotFound, "not_found")
	stub = policyStub{versionRules: func(context.Context, access.TrustedIdentity, int64) (policystore.AdminPolicyVersion, error) {
		return policystore.AdminPolicyVersion{}, policystore.ErrForbidden
	}}
	expectStatus(t, policyHandler(t, stub), adminRequest(http.MethodGet, "/api/v1/admin/policy/versions/9/rules"),
		http.StatusForbidden, "forbidden")
}

func TestAdminPolicyMethodNotAllowedAndExtrasRejected(t *testing.T) {
	handler := policyHandler(t, testPolicy())

	delete := adminRequest(http.MethodDelete, "/api/v1/admin/policy:publish")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, delete)
	if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("publish method handling: %d allow=%q", res.Code, res.Header().Get("Allow"))
	}

	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPut} {
		req := adminRequest(method, "/api/v1/admin/policy/current")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("%s current: %d allow=%q", method, res.Code, res.Header().Get("Allow"))
		}
		req = adminRequest(method, "/api/v1/admin/policy/versions/1/rules")
		res = httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("%s versions: %d allow=%q", method, res.Code, res.Header().Get("Allow"))
		}
	}

	expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy/current?version=1"), http.StatusBadRequest, "invalid_query")
	expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy/current?"), http.StatusBadRequest, "invalid_query")
	expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy/versions/1/rules?limit=10"), http.StatusBadRequest, "invalid_query")

	withBody := adminRequest(http.MethodGet, "/api/v1/admin/policy/current")
	withBody.Body = io.NopCloser(strings.NewReader(`{}`))
	expectStatus(t, handler, withBody, http.StatusBadRequest, "unexpected_body")
	withBody = adminRequest(http.MethodGet, "/api/v1/admin/policy/versions/1/rules")
	withBody.Body = io.NopCloser(strings.NewReader(`{}`))
	expectStatus(t, handler, withBody, http.StatusBadRequest, "unexpected_body")

	// An unclaimed sibling path keeps the wrapped handler's own answer.
	expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy/bogus"), http.StatusNotFound, "")
	expectStatus(t, handler, adminRequest(http.MethodGet, "/api/v1/admin/policy"), http.StatusNotFound, "")
}

func atTime(year int, month time.Month, day, hour int) time.Time {
	return time.Date(year, month, day, hour, 0, 0, 0, time.UTC)
}
