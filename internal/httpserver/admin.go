package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leileipei/Enterprise_IM/internal/access"
)

var (
	// ErrAuthUnavailable lets an authentication adapter distinguish an outage
	// from an invalid credential without exposing adapter details to clients.
	ErrAuthUnavailable = errors.New("authentication unavailable")
	uuidPattern        = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// VerifiedIdentity is issued by an authentication adapter after token
// verification and local user mapping. It must never be built from HTTP fields.
type VerifiedIdentity struct {
	TenantID  string
	UserID    string
	ExpiresAt time.Time
	Issuer    string `json:"-"`
	Subject   string `json:"-"`
}

type Authenticator interface {
	Authenticate(context.Context, string) (VerifiedIdentity, error)
}

type AdminService interface {
	GetManagedPerson(context.Context, access.TrustedIdentity, string) (access.Person, error)
	SearchManagedPeople(context.Context, access.TrustedIdentity, string, int) (access.SearchPage, error)
	EndMembership(context.Context, access.TrustedIdentity, string) error
	AssignMembership(context.Context, access.TrustedIdentity, access.AssignMembershipRequest) (string, error)
	AssignDepartment(context.Context, access.TrustedIdentity, access.AssignDepartmentRequest) (string, error)
	EndDepartmentAssignment(context.Context, access.TrustedIdentity, string) error
	CreateDepartment(context.Context, access.TrustedIdentity, access.CreateDepartmentRequest) (string, error)
	DisableDepartment(context.Context, access.TrustedIdentity, string) error
	EnableDepartment(context.Context, access.TrustedIdentity, string) error
	CreateUser(context.Context, access.TrustedIdentity, access.CreateUserRequest) (string, error)
	SetUserPassword(context.Context, access.TrustedIdentity, string, string) error
	DisableUserCredential(context.Context, access.TrustedIdentity, string) error
	SetUserStatus(context.Context, access.TrustedIdentity, string, string) error
	GrantAdminRole(context.Context, access.TrustedIdentity, access.GrantAdminRoleRequest) (string, error)
	RevokeAdminRole(context.Context, access.TrustedIdentity, string) error
	BindExternalIdentity(context.Context, access.TrustedIdentity, access.BindExternalIdentityRequest) error
	DisableExternalIdentity(context.Context, access.TrustedIdentity, string, string, string) error
	EnableExternalIdentity(context.Context, access.TrustedIdentity, string, string, string) error
	ListExternalIdentities(context.Context, access.TrustedIdentity, string) ([]access.ExternalIdentity, error)
	// The three directory reads below back the management console. Each returns
	// a truncation flag alongside its items so a caller can never mistake a
	// capped page for the whole directory.
	ListManagedOrganizations(context.Context, access.TrustedIdentity) ([]access.ManagedOrganization, bool, error)
	ListManagedDepartments(context.Context, access.TrustedIdentity, string) ([]access.ManagedDepartment, bool, error)
	ListMembershipAdminGrants(context.Context, access.TrustedIdentity, string) ([]access.AdminGrantView, bool, error)
}

// HandlerWithAdmin installs management routes only when both dependencies are
// supplied. Production enables it after configuring a real identity source.
func HandlerWithAdmin(database Pinger, authenticator Authenticator, admin AdminService) (http.Handler, error) {
	if authenticator == nil || admin == nil {
		return nil, errors.New("admin authentication and service are required")
	}
	health := newMux(database)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/admin" && !strings.HasPrefix(r.URL.Path, "/api/v1/admin/") {
			health.ServeHTTP(w, r)
			return
		}
		identity, ok := authenticateAdmin(w, r, authenticator)
		if !ok {
			return
		}
		switch {
		case r.URL.Path == "/api/v1/admin/users":
			switch r.Method {
			case http.MethodGet:
				searchAdminPeople(w, r, identity, admin)
			case http.MethodPost:
				createAdminUser(w, r, identity, admin)
			default:
				w.Header().Set("Allow", "GET, POST")
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
			}
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/users/"):
			segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/users/")
			hasSubPath := strings.Contains(segment, "/")
			switch r.Method {
			case http.MethodGet:
				target, sub, found := strings.Cut(segment, "/")
				switch {
				case !found:
					getAdminPerson(w, r, identity, admin)
				case sub == "identities":
					listAdminIdentities(w, r, identity, admin, target)
				default:
					rejectAdmin(w, r, http.StatusNotFound, "not_found")
				}
				return
			case http.MethodPatch:
				if hasSubPath {
					rejectAdmin(w, r, http.StatusNotFound, "not_found")
					return
				}
				patchAdminUser(w, r, identity, admin)
				return
			case http.MethodPost:
				dispatchAdminUserAction(w, r, identity, admin)
				return
			default:
				w.Header().Set("Allow", "GET, PATCH, POST")
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
		case r.URL.Path == "/api/v1/admin/memberships":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			assignAdminMembership(w, r, identity, admin)
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/memberships/"):
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			endAdminMembership(w, r, identity, admin)
		case r.URL.Path == "/api/v1/admin/departments":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			assignAdminDepartment(w, r, identity, admin)
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/departments/"):
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			adminDepartmentAction(w, r, identity, admin)
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/organizations/"):
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			createAdminDepartment(w, r, identity, admin)
		case r.URL.Path == "/api/v1/admin/grants":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			grantAdminRole(w, r, identity, admin)
		// The management console's read projections live under their own
		// namespace. Every existing /organizations, /departments and /grants
		// route is a write with a gate that pins its method handling, so adding
		// reads there would mean editing those gates.
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/directory/"):
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			dispatchAdminDirectory(w, r, identity, admin)
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/grants/"):
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			revokeAdminGrant(w, r, identity, admin)
		default:
			rejectAdmin(w, r, http.StatusNotFound, "not_found")
		}
	}), nil
}

func searchAdminPeople(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	params, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil || len(params) < 1 || len(params) > 2 || len(params["q"]) != 1 ||
		(len(params) == 2 && len(params["limit"]) != 1) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_search")
		return
	}
	for key := range params {
		if key != "q" && key != "limit" {
			rejectAdmin(w, r, http.StatusBadRequest, "invalid_search")
			return
		}
	}
	query := strings.TrimSpace(params.Get("q"))
	if query == "" || !utf8.ValidString(query) || strings.ContainsRune(query, 0) || utf8.RuneCountInString(query) > 100 {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_search")
		return
	}
	limit := 20
	if values, present := params["limit"]; present {
		parsed, err := strconv.Atoi(values[0])
		if err != nil || parsed < 1 || parsed > 50 {
			rejectAdmin(w, r, http.StatusBadRequest, "invalid_search")
			return
		}
		limit = parsed
	}
	page, err := admin.SearchManagedPeople(r.Context(), identity, query, limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := searchPageDTO{People: make([]searchPersonDTO, 0, len(page.People)), HasMore: page.HasMore}
	for _, person := range page.People {
		result.People = append(result.People, searchPersonDTO{ID: person.ID, EmployeeNo: person.EmployeeNo, DisplayName: person.DisplayName})
	}
	writeAdminJSON(w, http.StatusOK, result)
}

func getAdminPerson(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	target := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/users/")
	if strings.Contains(target, "/") {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	person, err := admin.GetManagedPerson(r.Context(), identity, target)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, personResponse(person))
}

// assignAdminMembershipRequest is the wire shape for assigning an additional
// organization membership. The acting administrator's tenant and identity come
// from the verified token; effective_to is an optional RFC3339 timestamp.
type assignAdminMembershipRequest struct {
	UserID         string     `json:"user_id"`
	OrganizationID string     `json:"organization_id"`
	Title          string     `json:"title"`
	EffectiveTo    *time.Time `json:"effective_to"`
}

func assignAdminMembership(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	var req assignAdminMembershipRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	membershipID, err := admin.AssignMembership(r.Context(), identity, access.AssignMembershipRequest{
		UserID:         req.UserID,
		OrganizationID: req.OrganizationID,
		Title:          req.Title,
		EffectiveTo:    req.EffectiveTo,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: membershipID})
}

// assignAdminDepartmentRequest is the wire shape for attaching a department to an
// existing organization membership. The acting administrator's tenant and identity
// come from the verified token; effective_to is an optional RFC3339 timestamp that
// must fall inside the parent membership's interval.
type assignAdminDepartmentRequest struct {
	MembershipID string     `json:"membership_id"`
	DepartmentID string     `json:"department_id"`
	EffectiveTo  *time.Time `json:"effective_to"`
}

func assignAdminDepartment(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	var req assignAdminDepartmentRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	userDepartmentID, err := admin.AssignDepartment(r.Context(), identity, access.AssignDepartmentRequest{
		MembershipID: req.MembershipID,
		DepartmentID: req.DepartmentID,
		EffectiveTo:  req.EffectiveTo,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: userDepartmentID})
}

func endAdminMembership(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/memberships/")
	if strings.Contains(segment, "/") {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	if !strings.HasSuffix(segment, ":end") {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	target := strings.TrimSuffix(segment, ":end")
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 {
		rejectAdmin(w, r, http.StatusBadRequest, "unexpected_body")
		return
	}
	if err := admin.EndMembership(r.Context(), identity, target); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// adminDepartmentAction dispatches the action-suffixed department operations.
// Both take no request body: their only arguments are the department id in the
// path and the verified identity, so no body field can be misread as input.
func adminDepartmentAction(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/departments/")
	if strings.Contains(segment, "/") {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	var target, action string
	switch {
	case strings.HasSuffix(segment, ":end"):
		target, action = strings.TrimSuffix(segment, ":end"), "end"
	case strings.HasSuffix(segment, ":disable"):
		target, action = strings.TrimSuffix(segment, ":disable"), "disable"
	case strings.HasSuffix(segment, ":enable"):
		target, action = strings.TrimSuffix(segment, ":enable"), "enable"
	default:
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 {
		rejectAdmin(w, r, http.StatusBadRequest, "unexpected_body")
		return
	}
	switch action {
	case "end":
		// Closes a department assignment without touching the parent organization
		// membership; leaving an organization stays a separate operation.
		err = admin.EndDepartmentAssignment(r.Context(), identity, target)
	case "disable":
		err = admin.DisableDepartment(r.Context(), identity, target)
	case "enable":
		err = admin.EnableDepartment(r.Context(), identity, target)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// createAdminDepartmentRequest is the wire shape for creating a department. The
// acting administrator's tenant and identity come from the verified token, and
// the organization comes from the path; only the descriptor is read from the body.
type createAdminDepartmentRequest struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	ParentID string `json:"parent_id"`
}

// createAdminDepartment creates a department inside the organization named by the
// path. Attaching an existing department to a membership remains
// POST /api/v1/admin/departments; the two operations are deliberately separate.
func createAdminDepartment(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	organizationID, action, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/organizations/"), "/")
	if !found || !validUUID(organizationID) || action != "departments" {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	var req createAdminDepartmentRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	parentID := strings.TrimSpace(req.ParentID)
	if parentID != "" && !validUUID(parentID) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return
	}
	departmentID, err := admin.CreateDepartment(r.Context(), identity, access.CreateDepartmentRequest{
		OrganizationID: organizationID,
		Code:           req.Code,
		Name:           req.Name,
		ParentID:       parentID,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: departmentID})
}

// grantAdminRoleRequest is the wire shape for creating an administrator grant.
// The acting administrator's tenant and identity come from the verified token.
type grantAdminRoleRequest struct {
	MembershipID        string `json:"membership_id"`
	Role                string `json:"role"`
	ScopeOrganizationID string `json:"scope_organization_id"`
}

func grantAdminRole(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	var req grantAdminRoleRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	grantID, err := admin.GrantAdminRole(r.Context(), identity, access.GrantAdminRoleRequest{
		MembershipID:        req.MembershipID,
		Role:                req.Role,
		ScopeOrganizationID: req.ScopeOrganizationID,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: grantID})
}

func revokeAdminGrant(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/grants/")
	if !strings.HasSuffix(segment, ":revoke") {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	target := strings.TrimSuffix(segment, ":revoke")
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 {
		rejectAdmin(w, r, http.StatusBadRequest, "unexpected_body")
		return
	}
	if err := admin.RevokeAdminRole(r.Context(), identity, target); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// createAdminUserRequest is the wire shape for provisioning a user. The acting
// administrator's tenant and identity come from the verified token, never here.
type createAdminUserRequest struct {
	OrganizationID  string `json:"organization_id"`
	EmployeeNo      string `json:"employee_no"`
	DisplayName     string `json:"display_name"`
	Title           string `json:"title"`
	InitialPassword string `json:"initial_password"`
}

func createAdminUser(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	var req createAdminUserRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	if !validUUID(strings.TrimSpace(req.OrganizationID)) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return
	}
	userID, err := admin.CreateUser(r.Context(), identity, access.CreateUserRequest{
		OrganizationID:   req.OrganizationID,
		GlobalEmployeeNo: req.EmployeeNo,
		DisplayName:      req.DisplayName,
		Title:            req.Title,
		InitialPassword:  req.InitialPassword,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusCreated, struct {
		ID string `json:"id"`
	}{ID: userID})
}

// patchAdminUser changes a user's lifecycle status (freeze, restore, depart).
// The acting administrator's tenant and identity come from the verified token;
// only the target status is read from the body.
func patchAdminUser(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	target := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/users/")
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if err := admin.SetUserStatus(r.Context(), identity, target, body.Status); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// dispatchAdminUserAction routes a POST under /api/v1/admin/users/{id}/... to the
// action named by the trailing segment.
func dispatchAdminUserAction(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/users/")
	userID, action, found := strings.Cut(segment, "/")
	if !found || !validUUID(userID) {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	switch action {
	case "password":
		setAdminPassword(w, r, identity, admin, userID)
	case "credential:disable":
		disableAdminCredential(w, r, identity, admin, userID)
	case "identities":
		bindAdminIdentity(w, r, identity, admin, userID)
	case "identity:disable":
		setAdminIdentityStatus(w, r, identity, admin, userID, false)
	case "identity:enable":
		setAdminIdentityStatus(w, r, identity, admin, userID, true)
	default:
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
	}
}

func setAdminPassword(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, userID string) {
	var body struct {
		Password string `json:"password"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	if err := admin.SetUserPassword(r.Context(), identity, userID, body.Password); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func disableAdminCredential(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, userID string) {
	if err := admin.DisableUserCredential(r.Context(), identity, userID); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// listAdminIdentities returns a user's provider bindings. The target comes from
// the path; a malformed target is a bad request, exactly as for the person route.
func listAdminIdentities(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, target string) {
	if !validUUID(target) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	identities, err := admin.ListExternalIdentities(r.Context(), identity, target)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAdminJSON(w, http.StatusOK, identityListResponse(identities))
}

func bindAdminIdentity(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, userID string) {
	var body identityBody
	if !readJSONBody(w, r, &body) {
		return
	}
	if err := admin.BindExternalIdentity(r.Context(), identity, access.BindExternalIdentityRequest{
		UserID:  userID,
		Issuer:  body.Issuer,
		Subject: body.Subject,
	}); err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// setAdminIdentityStatus drives the disable and enable actions, which differ only
// in the direction and in the code the service reports on a repeat call.
func setAdminIdentityStatus(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, userID string, enable bool) {
	var body identityBody
	if !readJSONBody(w, r, &body) {
		return
	}
	var err error
	if enable {
		err = admin.EnableExternalIdentity(r.Context(), identity, userID, body.Issuer, body.Subject)
	} else {
		err = admin.DisableExternalIdentity(r.Context(), identity, userID, body.Issuer, body.Subject)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// readJSONBody reads a bounded JSON request body into v, writing a 400 and
// reporting false when the body is missing, oversized, or not valid JSON.
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8192))
	if err != nil || len(body) == 0 {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return false
	}
	if json.Unmarshal(body, v) != nil {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}

func validUUID(value string) bool { return uuidPattern.MatchString(value) }

func authenticateAdmin(w http.ResponseWriter, r *http.Request, authenticator Authenticator) (access.TrustedIdentity, bool) {
	verified, ok := authenticateBearer(w, r, authenticator)
	if !ok {
		return access.TrustedIdentity{}, false
	}
	memberships := r.Header.Values("X-Acting-Membership-ID")
	if len(memberships) != 1 || !validUUID(memberships[0]) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_acting_membership")
		return access.TrustedIdentity{}, false
	}
	return access.TrustedIdentity{TenantID: verified.TenantID, UserID: verified.UserID, ActingMembershipID: memberships[0]}, true
}

func authenticateBearer(w http.ResponseWriter, r *http.Request, authenticator Authenticator) (VerifiedIdentity, bool) {
	w.Header().Set("Cache-Control", "no-store")
	verified, status, code := bearerIdentity(r.Context(), r, authenticator)
	if status != 0 {
		return denyBearer(w, r, status, code)
	}
	return verified, true
}

// Shared parsing performs no logging; each route chooses its safe rejection policy.
func bearerIdentity(ctx context.Context, r *http.Request, authenticator Authenticator) (VerifiedIdentity, int, string) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return VerifiedIdentity{}, 401, "unauthorized"
	}
	scheme, token, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t\r\n") || len(token) > 8192 {
		return VerifiedIdentity{}, 401, "unauthorized"
	}
	verified, err := authenticator.Authenticate(ctx, token)
	if errors.Is(err, ErrAuthUnavailable) {
		return VerifiedIdentity{}, 503, "unavailable"
	}
	if err != nil || !validUUID(verified.TenantID) || !validUUID(verified.UserID) {
		return VerifiedIdentity{}, 401, "unauthorized"
	}
	return verified, 0, ""
}

func denyBearer(w http.ResponseWriter, r *http.Request, status int, code string) (VerifiedIdentity, bool) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	rejectAdmin(w, r, status, code)
	return VerifiedIdentity{}, false
}

func rejectAdmin(w http.ResponseWriter, r *http.Request, status int, code string) {
	slog.WarnContext(r.Context(), "protected request rejected", "path", r.URL.Path, "error_code", code)
	writeAdminError(w, status, code)
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrInvalidIdentity):
		writeAdminError(w, http.StatusForbidden, "invalid_identity")
	case errors.Is(err, access.ErrNotFound):
		writeAdminError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, access.ErrConflict):
		writeAdminError(w, http.StatusConflict, "conflict")
	case errors.Is(err, access.ErrInvalidSearch):
		writeAdminError(w, http.StatusBadRequest, "invalid_search")
	case errors.Is(err, access.ErrInvalidRequest):
		writeAdminError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, access.ErrPasswordTooShort):
		writeAdminError(w, http.StatusBadRequest, "password_too_short")
	case errors.Is(err, access.ErrEmployeeNoTaken):
		writeAdminError(w, http.StatusConflict, "employee_no_taken")
	case errors.Is(err, access.ErrDepartmentCodeTaken):
		writeAdminError(w, http.StatusConflict, "department_code_taken")
	case errors.Is(err, access.ErrIdentitySubjectTaken):
		writeAdminError(w, http.StatusConflict, "subject_taken")
	default:
		slog.Error("admin service unavailable", "error", err)
		writeAdminError(w, http.StatusServiceUnavailable, "unavailable")
	}
}

func writeAdminError(w http.ResponseWriter, status int, code string) {
	writeAdminJSON(w, status, struct {
		ErrorCode string `json:"error_code"`
		Message   string `json:"message"`
	}{ErrorCode: code, Message: http.StatusText(status)})
}

func writeAdminJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type departmentDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type membershipDTO struct {
	ID               string          `json:"id"`
	OrganizationID   string          `json:"organization_id"`
	OrganizationName string          `json:"organization_name"`
	Title            string          `json:"title"`
	IsPrimary        bool            `json:"is_primary"`
	Departments      []departmentDTO `json:"departments"`
}

// personDTO reports the user's lifecycle status alongside their memberships. A
// departed or frozen user keeps their membership rows, so the console can show
// what an account still holds while explaining why it cannot sign in.
type personDTO struct {
	ID          string          `json:"id"`
	DisplayName string          `json:"display_name"`
	Status      string          `json:"status"`
	Memberships []membershipDTO `json:"memberships"`
}

type searchPersonDTO struct {
	ID          string `json:"id"`
	EmployeeNo  string `json:"employee_no"`
	DisplayName string `json:"display_name"`
}

type searchPageDTO struct {
	People  []searchPersonDTO `json:"people"`
	HasMore bool              `json:"has_more"`
}

// identityBody is the wire shape for every external-identity write. The user is
// named by the path, so it never appears here.
type identityBody struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

type externalIdentityDTO struct {
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type identityListDTO struct {
	Identities []externalIdentityDTO `json:"identities"`
}

// identityListResponse never emits a nil slice, so a user without bindings reads
// as an empty list rather than as null.
func identityListResponse(identities []access.ExternalIdentity) identityListDTO {
	result := identityListDTO{Identities: make([]externalIdentityDTO, 0, len(identities))}
	for _, item := range identities {
		result.Identities = append(result.Identities, externalIdentityDTO{
			Issuer:    item.Issuer,
			Subject:   item.Subject,
			Status:    item.Status,
			CreatedAt: item.CreatedAt,
		})
	}
	return result
}

func personResponse(person access.Person) personDTO {
	result := personDTO{ID: person.ID, DisplayName: person.DisplayName, Status: person.Status, Memberships: make([]membershipDTO, 0, len(person.Memberships))}
	for _, membership := range person.Memberships {
		item := membershipDTO{ID: membership.ID, OrganizationID: membership.OrganizationID, OrganizationName: membership.OrganizationName, Title: membership.Title, IsPrimary: membership.IsPrimary, Departments: make([]departmentDTO, 0, len(membership.Departments))}
		for _, department := range membership.Departments {
			item.Departments = append(item.Departments, departmentDTO{ID: department.ID, Name: department.Name})
		}
		result.Memberships = append(result.Memberships, item)
	}
	return result
}
