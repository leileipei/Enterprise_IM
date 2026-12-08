package httpserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/policy"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

// maxPolicySnapshotBytes bounds one publication request. A rule costs roughly
// 300 bytes on the wire, so this cap also bounds the rule count long before
// maxPolicyRules does.
const (
	maxPolicySnapshotBytes = 65536
	maxPolicyRules         = 200
	// maxPolicyVersion keeps a path-parsed version inside int64 with room to
	// spare; policy_versions.version is a bigint that in practice never
	// approaches it.
	maxPolicyVersion = 1_000_000_000_000
)

// AdminPolicyService is the management surface over the communication policy
// store. Publish is the only write: it stores one complete immutable snapshot
// and advances the tenant's current version in the same transaction. There is
// deliberately no incremental draft endpoint, because the policy_current
// trigger requires a version to advance by exactly one, so an abandoned draft
// would block every later version permanently.
type AdminPolicyService interface {
	Publish(context.Context, access.TrustedIdentity, int64, []policy.Rule, string) (int64, error)
	CurrentPolicyRules(context.Context, access.TrustedIdentity) (policystore.AdminPolicyVersion, error)
	PolicyVersionRules(context.Context, access.TrustedIdentity, int64) (policystore.AdminPolicyVersion, error)
}

// HandlerWithAdminPolicy installs the communication policy management routes.
// It wraps an existing handler and only claims the /api/v1/admin/policy paths,
// so it must be installed after HandlerWithAdmin to sit outside it.
func HandlerWithAdminPolicy(next http.Handler, authenticator Authenticator, service AdminPolicyService) (http.Handler, error) {
	if next == nil || authenticator == nil || service == nil {
		return nil, errors.New("policy management route requires handler, authentication and service")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAdminPolicyPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		id, ok := authenticateAdmin(w, r, authenticator)
		if !ok {
			return
		}
		switch {
		case r.URL.Path == "/api/v1/admin/policy:publish":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			publishAdminPolicy(w, r, id, service)
		case r.URL.Path == "/api/v1/admin/policy/current":
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			readAdminPolicyCurrent(w, r, id, service)
		case strings.HasPrefix(r.URL.Path, "/api/v1/admin/policy/versions/"):
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				rejectAdmin(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
				return
			}
			readAdminPolicyVersion(w, r, id, service)
		default:
			rejectAdmin(w, r, http.StatusNotFound, "not_found")
		}
	}), nil
}

// isAdminPolicyPath claims the exact publication path, the two read paths, and
// the version prefix. Anything else under /api/v1/admin/policy is left to the
// wrapped handler so an unknown sibling route keeps its own 404.
func isAdminPolicyPath(path string) bool {
	return path == "/api/v1/admin/policy:publish" ||
		path == "/api/v1/admin/policy/current" ||
		strings.HasPrefix(path, "/api/v1/admin/policy/versions/")
}

// policyPublishBody is the wire shape of one publication. expected_version is
// the version the operator believes is live; a mismatch is a conflict, not a
// silent overwrite. There is no tenant field: the tenant always comes from the
// verified identity.
type policyPublishBody struct {
	ExpectedVersion int64            `json:"expected_version"`
	Reason          string           `json:"reason"`
	Rules           []policyRuleBody `json:"rules"`
}

// policyRuleBody omits tenant_id on purpose. effective_to is a pointer so an
// absent or null value stays absent instead of becoming the zero time, which
// the database rejects for allow and exception_allow effects.
type policyRuleBody struct {
	RuleID               string     `json:"rule_id"`
	Effect               string     `json:"effect"`
	Action               string     `json:"action"`
	SourceOrganizationID string     `json:"source_organization_id"`
	TargetOrganizationID string     `json:"target_organization_id"`
	SourceMembershipID   string     `json:"source_membership_id"`
	TargetMembershipID   string     `json:"target_membership_id"`
	Bidirectional        bool       `json:"bidirectional"`
	OverrideRuleID       string     `json:"override_rule_id"`
	RequestedByUserID    string     `json:"requested_by_user_id"`
	ApprovedByUserID     string     `json:"approved_by_user_id"`
	CrossLegalApproved   bool       `json:"cross_legal_approved"`
	Reason               string     `json:"reason"`
	EffectiveFrom        time.Time  `json:"effective_from"`
	EffectiveTo          *time.Time `json:"effective_to"`
}

// toRule maps the wire shape onto policy.Rule and stamps the verified tenant,
// so a request can never name another tenant's rules.
func (b policyRuleBody) toRule(tenantID string) policy.Rule {
	rule := policy.Rule{
		ID:                   b.RuleID,
		TenantID:             tenantID,
		Effect:               policy.Effect(b.Effect),
		Action:               policy.Action(b.Action),
		SourceOrganizationID: b.SourceOrganizationID,
		TargetOrganizationID: b.TargetOrganizationID,
		SourceMembershipID:   b.SourceMembershipID,
		TargetMembershipID:   b.TargetMembershipID,
		Bidirectional:        b.Bidirectional,
		OverrideRuleID:       b.OverrideRuleID,
		RequestedBy:          b.RequestedByUserID,
		ApprovedBy:           b.ApprovedByUserID,
		CrossLegalApproved:   b.CrossLegalApproved,
		Reason:               b.Reason,
		EffectiveFrom:        b.EffectiveFrom,
	}
	if b.EffectiveTo != nil {
		rule.EffectiveTo = *b.EffectiveTo
	}
	return rule
}

func publishAdminPolicy(w http.ResponseWriter, r *http.Request, id access.TrustedIdentity, service AdminPolicyService) {
	var body policyPublishBody
	// decodeReceiptJSON is the shared strict decoder: exact top-level key set,
	// no duplicates, no nulls, valid UTF-8, bounded bytes. Reusing it keeps one
	// definition of "malformed body" across the management surface.
	if !decodeReceiptJSON(r, maxPolicySnapshotBytes, []string{"expected_version", "reason", "rules"}, &body) {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return
	}
	if body.ExpectedVersion < 0 || len(body.Rules) > maxPolicyRules {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_request")
		return
	}
	rules := make([]policy.Rule, 0, len(body.Rules))
	for _, item := range body.Rules {
		rules = append(rules, item.toRule(id.TenantID))
	}
	version, err := service.Publish(r.Context(), id, body.ExpectedVersion, rules, body.Reason)
	if err != nil {
		writePolicyAdminError(w, err, version)
		return
	}
	writeAdminJSON(w, http.StatusOK, struct {
		Version   int64  `json:"version"`
		Reason    string `json:"reason"`
		RuleCount int    `json:"rule_count"`
	}{version, body.Reason, len(rules)})
}

func readAdminPolicyCurrent(w http.ResponseWriter, r *http.Request, id access.TrustedIdentity, service AdminPolicyService) {
	if !rejectAdminPolicyExtras(w, r) {
		return
	}
	view, err := service.CurrentPolicyRules(r.Context(), id)
	if err != nil {
		writePolicyAdminError(w, err, 0)
		return
	}
	writeAdminJSON(w, http.StatusOK, policyVersionResponse(view))
}

func readAdminPolicyVersion(w http.ResponseWriter, r *http.Request, id access.TrustedIdentity, service AdminPolicyService) {
	if !rejectAdminPolicyExtras(w, r) {
		return
	}
	segment, sub, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/policy/versions/"), "/")
	if !found || sub != "rules" {
		rejectAdmin(w, r, http.StatusNotFound, "not_found")
		return
	}
	version, ok := parsePolicyVersion(segment)
	if !ok {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_version")
		return
	}
	view, err := service.PolicyVersionRules(r.Context(), id, version)
	if err != nil {
		writePolicyAdminError(w, err, 0)
		return
	}
	writeAdminJSON(w, http.StatusOK, policyVersionResponse(view))
}

// rejectAdminPolicyExtras refuses query strings and request bodies on the read
// routes. These endpoints take no parameters beyond the path, so accepting
// either would invite a caller to believe a filter applied when it did not.
func rejectAdminPolicyExtras(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		rejectAdmin(w, r, http.StatusBadRequest, "invalid_query")
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) > 0 {
		rejectAdmin(w, r, http.StatusBadRequest, "unexpected_body")
		return false
	}
	return true
}

// parsePolicyVersion accepts a canonical decimal in [1, maxPolicyVersion] and
// nothing else: no sign, no leading zero, no exponent, no surrounding space.
func parsePolicyVersion(raw string) (int64, bool) {
	version, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || version < 1 || version > maxPolicyVersion || strconv.FormatInt(version, 10) != raw {
		return 0, false
	}
	return version, true
}

func writePolicyAdminError(w http.ResponseWriter, err error, currentVersion int64) {
	switch {
	case errors.Is(err, policystore.ErrForbidden):
		writeAdminError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, policystore.ErrInvalidRules):
		writeAdminError(w, http.StatusBadRequest, "invalid_rules")
	case errors.Is(err, policystore.ErrVersionConflict):
		// Publish returns the live version alongside the conflict so the
		// operator can re-read and retry instead of guessing.
		writeAdminJSON(w, http.StatusConflict, struct {
			ErrorCode      string `json:"error_code"`
			Message        string `json:"message"`
			CurrentVersion int64  `json:"current_version"`
		}{ErrorCode: "version_conflict", Message: http.StatusText(http.StatusConflict), CurrentVersion: currentVersion})
	case errors.Is(err, policystore.ErrPolicyVersionNotFound):
		writeAdminError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, access.ErrInvalidIdentity):
		writeAdminError(w, http.StatusForbidden, "invalid_identity")
	default:
		// ErrAuditUnavailable and every driver failure land here: a policy
		// read or write that cannot be audited is an outage, never a success.
		writeAdminError(w, http.StatusServiceUnavailable, "unavailable")
	}
}

type policyRuleDTO struct {
	RuleID               string     `json:"rule_id"`
	Effect               string     `json:"effect"`
	Action               string     `json:"action"`
	SourceOrganizationID string     `json:"source_organization_id,omitempty"`
	TargetOrganizationID string     `json:"target_organization_id,omitempty"`
	SourceMembershipID   string     `json:"source_membership_id,omitempty"`
	TargetMembershipID   string     `json:"target_membership_id,omitempty"`
	Bidirectional        bool       `json:"bidirectional"`
	OverrideRuleID       string     `json:"override_rule_id,omitempty"`
	RequestedByUserID    string     `json:"requested_by_user_id,omitempty"`
	ApprovedByUserID     string     `json:"approved_by_user_id,omitempty"`
	CrossLegalApproved   bool       `json:"cross_legal_approved"`
	Reason               string     `json:"reason"`
	EffectiveFrom        time.Time  `json:"effective_from"`
	EffectiveTo          *time.Time `json:"effective_to"`
}

// policyVersionDTO renders one version. Version 0 with empty optional fields
// means the tenant has published no policy yet.
type policyVersionDTO struct {
	Version         int64           `json:"version"`
	Status          string          `json:"status,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	PublishedByUser string          `json:"published_by_user_id,omitempty"`
	PublishedAt     *time.Time      `json:"published_at"`
	Rules           []policyRuleDTO `json:"rules"`
}

func policyVersionResponse(view policystore.AdminPolicyVersion) policyVersionDTO {
	rules := make([]policyRuleDTO, 0, len(view.Rules))
	for _, rule := range view.Rules {
		rules = append(rules, policyRuleDTO{
			RuleID:               rule.ID,
			Effect:               string(rule.Effect),
			Action:               string(rule.Action),
			SourceOrganizationID: rule.SourceOrganizationID,
			TargetOrganizationID: rule.TargetOrganizationID,
			SourceMembershipID:   rule.SourceMembershipID,
			TargetMembershipID:   rule.TargetMembershipID,
			Bidirectional:        rule.Bidirectional,
			OverrideRuleID:       rule.OverrideRuleID,
			RequestedByUserID:    rule.RequestedByUserID,
			ApprovedByUserID:     rule.ApprovedByUserID,
			CrossLegalApproved:   rule.CrossLegalApproved,
			Reason:               rule.Reason,
			EffectiveFrom:        rule.EffectiveFrom,
			EffectiveTo:          rule.EffectiveTo,
		})
	}
	return policyVersionDTO{
		Version:         view.Version,
		Status:          view.Status,
		Reason:          view.Reason,
		PublishedByUser: view.PublishedByUser,
		PublishedAt:     view.PublishedAt,
		Rules:           rules,
	}
}
