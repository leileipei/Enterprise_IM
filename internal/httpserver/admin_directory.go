package httpserver

import (
	"net/http"
	"strings"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/access"
)

// dispatchAdminDirectory routes the three read projections under
// /api/v1/admin/directory. It claims only these exact shapes; anything else
// under the namespace is a 404 rather than a silent pass-through, so a typo in
// a console build shows up as a routing error instead of an empty list.
func dispatchAdminDirectory(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	// No trailing-slash tolerance: the rest of the admin router matches exact
	// paths, and silently folding "/organizations/" onto "/organizations" would
	// make a typo look like a working route.
	segment := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/directory/")
	switch {
	case segment == "organizations":
		listAdminOrganizations(w, r, identity, admin)
	case strings.HasPrefix(segment, "organizations/"):
		organizationID, action, found := cutDirectorySegment(strings.TrimPrefix(segment, "organizations/"))
		if !found || action != "departments" || !validUUID(organizationID) {
			rejectAdmin(w, r, http.StatusNotFound, "not_found")
			return
		}
		listAdminOrganizationDepartments(w, r, identity, admin, organizationID)
	case strings.HasPrefix(segment, "memberships/"):
		membershipID, action, found := cutDirectorySegment(strings.TrimPrefix(segment, "memberships/"))
		if !found || action != "grants" || !validUUID(membershipID) {
			rejectAdmin(w, r, http.StatusNotFound, "not_found")
			return
		}
		listAdminMembershipGrants(w, r, identity, admin, membershipID)
	default:
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
	}
}

// cutDirectorySegment splits "id/action" into exactly two segments. "id/" yields
// an empty action and "id" yields none at all; both are reported as an unknown
// route rather than as a route with a blank action.
func cutDirectorySegment(rest string) (string, string, bool) {
	id, action, found := strings.Cut(rest, "/")
	if !found || action == "" {
		return "", "", false
	}
	return id, action, true
}

// listAdminOrganizations answers GET /api/v1/admin/directory/organizations. It
// takes no parameters: a directory read is either in scope or not, and accepting
// a filter here would invite a caller to believe the filter applied when it did
// not.
func listAdminOrganizations(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService) {
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_query")
		return
	}
	organizations, truncated, err := admin.ListManagedOrganizations(r.Context(), identity)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	items := make([]managedOrganizationDTO, 0, len(organizations))
	for _, organization := range organizations {
		items = append(items, managedOrganizationDTO{
			ID: organization.ID, Code: organization.Code, Name: organization.Name,
			OrgType: organization.OrgType, Status: organization.Status, ParentID: organization.ParentID,
		})
	}
	writeAdminJSON(w, http.StatusOK, struct {
		Organizations []managedOrganizationDTO `json:"organizations"`
		Truncated     bool                     `json:"truncated"`
	}{Organizations: items, Truncated: truncated})
}

// listAdminOrganizationDepartments answers
// GET /api/v1/admin/directory/organizations/{id}/departments. An organization outside the
// caller's scope surfaces as the service's not-found, which writeServiceError
// renders as 404 — the endpoint neither confirms nor denies that the
// organization exists.
func listAdminOrganizationDepartments(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, organizationID string) {
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_query")
		return
	}
	departments, truncated, err := admin.ListManagedDepartments(r.Context(), identity, organizationID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	items := make([]managedDepartmentDTO, 0, len(departments))
	for _, department := range departments {
		items = append(items, managedDepartmentDTO{
			ID: department.ID, Code: department.Code, Name: department.Name,
			ParentID: department.ParentID, Status: department.Status,
		})
	}
	writeAdminJSON(w, http.StatusOK, struct {
		Departments []managedDepartmentDTO `json:"departments"`
		Truncated   bool                   `json:"truncated"`
	}{Departments: items, Truncated: truncated})
}

// listAdminMembershipGrants answers
// GET /api/v1/admin/directory/memberships/{id}/grants. The read is keyed by
// membership because grants attach to a membership, not to a person: one person
// can hold several. An unscoped "list every grant" is deliberately not offered —
// it would need pagination and would expose the whole tenant's administrator
// roster to any scoped administrator.
func listAdminMembershipGrants(w http.ResponseWriter, r *http.Request, identity access.TrustedIdentity, admin AdminService, membershipID string) {
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_query")
		return
	}
	grantsFound, truncated, err := admin.ListMembershipAdminGrants(r.Context(), identity, membershipID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	items := make([]adminGrantDTO, 0, len(grantsFound))
	for _, grant := range grantsFound {
		items = append(items, adminGrantDTO{
			ID: grant.ID, MembershipID: grant.MembershipID, MembershipOrgID: grant.MembershipOrgID,
			Role: grant.Role, ScopeOrganizationID: grant.ScopeOrganizationID, Status: grant.Status,
			EffectiveFrom: grant.EffectiveFrom, EffectiveTo: grant.EffectiveTo,
		})
	}
	writeAdminJSON(w, http.StatusOK, struct {
		Grants    []adminGrantDTO `json:"grants"`
		Truncated bool            `json:"truncated"`
	}{Grants: items, Truncated: truncated})
}

type managedOrganizationDTO struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	OrgType  string `json:"org_type"`
	Status   string `json:"status"`
	ParentID string `json:"parent_id,omitempty"`
}

type managedDepartmentDTO struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	ParentID string `json:"parent_id,omitempty"`
	Status   string `json:"status"`
}

// adminGrantDTO carries revoked rows as well as active ones: an administrator
// reconciling who holds rights needs the history, and the status field says
// which is which.
type adminGrantDTO struct {
	ID                  string     `json:"id"`
	MembershipID        string     `json:"membership_id"`
	MembershipOrgID     string     `json:"membership_organization_id"`
	Role                string     `json:"role"`
	ScopeOrganizationID string     `json:"scope_organization_id,omitempty"`
	Status              string     `json:"status"`
	EffectiveFrom       time.Time  `json:"effective_from"`
	EffectiveTo         *time.Time `json:"effective_to"`
}
