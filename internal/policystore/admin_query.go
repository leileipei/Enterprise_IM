package policystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/policy"
)

// ErrPolicyVersionNotFound marks a version number this tenant has neither
// published nor drafted. policy_versions.version carries CHECK (version > 0),
// so a non-positive argument can never match a row and is reported the same
// way instead of as a separate invalid-argument error; callers learn nothing
// about versions belonging to other tenants either way.
var ErrPolicyVersionNotFound = errors.New("policy version not found")

// AdminRule is the management projection of one policy_rules row. It carries
// every column so an operator reads back exactly what is enforced, without a
// second query and without re-deriving anything the engine derives.
type AdminRule struct {
	ID                   string
	Effect               policy.Effect
	Action               policy.Action
	SourceOrganizationID string
	TargetOrganizationID string
	SourceMembershipID   string
	TargetMembershipID   string
	Bidirectional        bool
	OverrideRuleID       string
	RequestedByUserID    string
	ApprovedByUserID     string
	CrossLegalApproved   bool
	Reason               string
	EffectiveFrom        time.Time
	EffectiveTo          *time.Time
}

// AdminPolicyVersion is one policy_versions header together with its rules.
// Version 0 with no rules is the honest reading of a tenant that has published
// nothing yet; it is a result, not an error, so a client can tell "no policy"
// apart from "policy unreadable".
type AdminPolicyVersion struct {
	Version         int64
	Status          string
	Reason          string
	PublishedByUser string
	PublishedAt     *time.Time
	Rules           []AdminRule
}

// Rules is always non-nil so a JSON body renders [] rather than null.
func emptyPolicyVersion(version int64) AdminPolicyVersion {
	return AdminPolicyVersion{Version: version, Rules: []AdminRule{}}
}

// authorizePolicyAdmin gates the publication write and both new read
// projections on an active group_admin grant over the acting membership.
// It keeps authorizedPublisher's historical name for the underlying check and
// adds the lock-then-recheck the write path already performs: the share locks
// it takes mean a membership, grant, or organization ending while this request
// waits is observed at a fresh timestamp instead of being served from the
// pre-wait snapshot. Reads pay the same share locks the write path pays; that
// is the deliberate cost of one authorization rule for the whole surface.
func authorizePolicyAdmin(ctx context.Context, tx pgx.Tx, id access.TrustedIdentity, now func() time.Time) (time.Time, bool, error) {
	at := now()
	authorized, err := authorizedPublisher(ctx, tx, id, at)
	if err != nil {
		return at, false, err
	}
	if fresh := now(); fresh.After(at) {
		at = fresh
		if authorized, err = authorizedPublisher(ctx, tx, id, at); err != nil {
			return at, false, err
		}
	}
	return at, authorized, nil
}

// auditPolicyRead records an administrative read in the same transaction as
// the data it exposes, matching how access.ListExternalIdentities and
// access.ListLegalHolds audit their list endpoints. A read that cannot be
// audited does not return its data.
func auditPolicyRead(ctx context.Context, tx pgx.Tx, id access.TrustedIdentity, action string, at time.Time) error {
	_, err := tx.Exec(ctx, `
INSERT INTO audit_events (tenant_id,actor_user_id,acting_membership_id,action,resource_type,outcome,reason,occurred_at)
VALUES ($1,$2,$3,$4,'policy_version','allow',$5,$6)`,
		id.TenantID, id.UserID, id.ActingMembershipID, action, "read_policy_rules", at)
	return err
}

// readPolicyVersion reads one version's header and rules inside a transaction
// the caller has already authorized. It performs no authorization of its own.
// Nullable identifiers are coalesced in SQL rather than scanned as pointers, so
// a NULL column cannot surface as a scan error.
func readPolicyVersion(ctx context.Context, tx pgx.Tx, tenantID string, version int64) (AdminPolicyVersion, error) {
	view := emptyPolicyVersion(version)
	err := tx.QueryRow(ctx, `
SELECT status, reason, published_by_user_id, published_at
FROM policy_versions WHERE tenant_id=$1 AND version=$2`, tenantID, version).
		Scan(&view.Status, &view.Reason, &view.PublishedByUser, &view.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminPolicyVersion{}, ErrPolicyVersionNotFound
	}
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	rows, err := tx.Query(ctx, `
SELECT rule_id, effect, action,
       coalesce(source_organization_id::text,''), coalesce(target_organization_id::text,''),
       coalesce(source_membership_id::text,''), coalesce(target_membership_id::text,''),
       bidirectional, coalesce(override_rule_id,''),
       coalesce(requested_by_user_id::text,''), coalesce(approved_by_user_id::text,''),
       cross_legal_approved, reason, effective_from, effective_to
FROM policy_rules WHERE tenant_id=$1 AND version=$2 ORDER BY rule_id`, tenantID, version)
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var rule AdminRule
		if err := rows.Scan(&rule.ID, &rule.Effect, &rule.Action,
			&rule.SourceOrganizationID, &rule.TargetOrganizationID,
			&rule.SourceMembershipID, &rule.TargetMembershipID,
			&rule.Bidirectional, &rule.OverrideRuleID,
			&rule.RequestedByUserID, &rule.ApprovedByUserID,
			&rule.CrossLegalApproved, &rule.Reason, &rule.EffectiveFrom, &rule.EffectiveTo); err != nil {
			return AdminPolicyVersion{}, err
		}
		view.Rules = append(view.Rules, rule)
	}
	if err := rows.Err(); err != nil {
		return AdminPolicyVersion{}, err
	}
	return view, nil
}

// openPolicyReadTx begins the read transaction, authorizes the caller as a
// group_admin, and hands back the transaction plus the timestamp every later
// judgment must use. The caller must Rollback; a successful read must Commit.
func (s Service) openPolicyReadTx(ctx context.Context, id access.TrustedIdentity) (pgx.Tx, time.Time, error) {
	if s.DB == nil {
		return nil, time.Time{}, ErrForbidden
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	at, authorized, err := authorizePolicyAdmin(ctx, tx, id, s.now)
	if err != nil {
		tx.Rollback(ctx)
		return nil, time.Time{}, err
	}
	if !authorized {
		tx.Rollback(ctx)
		return nil, time.Time{}, ErrForbidden
	}
	// at is the rechecked timestamp; every later judgment in the caller uses it.
	return tx, at, nil
}

// CurrentPolicyRules returns the tenant's live policy: the version
// policy_current points at, plus that version's rules. A tenant that has
// published nothing gets Version 0 and no rules.
func (s Service) CurrentPolicyRules(ctx context.Context, id access.TrustedIdentity) (AdminPolicyVersion, error) {
	tx, at, err := s.openPolicyReadTx(ctx, id)
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	defer tx.Rollback(ctx)
	var version int64
	err = tx.QueryRow(ctx, "SELECT current_version FROM policy_current WHERE tenant_id=$1", id.TenantID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		view := emptyPolicyVersion(0)
		if err := auditPolicyRead(ctx, tx, id, "policy_current_read", at); err != nil {
			return AdminPolicyVersion{}, errors.Join(ErrAuditUnavailable, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return AdminPolicyVersion{}, err
		}
		return view, nil
	}
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	view, err := readPolicyVersion(ctx, tx, id.TenantID, version)
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	if err := auditPolicyRead(ctx, tx, id, "policy_current_read", at); err != nil {
		return AdminPolicyVersion{}, errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return AdminPolicyVersion{}, err
	}
	return view, nil
}

// PolicyVersionRules reads one specific version's rules. Versions below 1 can
// never exist and are reported as not found, exactly as an unpublished number
// is, so the endpoint discloses no version numbering.
func (s Service) PolicyVersionRules(ctx context.Context, id access.TrustedIdentity, version int64) (AdminPolicyVersion, error) {
	if version < 1 {
		return AdminPolicyVersion{}, ErrPolicyVersionNotFound
	}
	tx, at, err := s.openPolicyReadTx(ctx, id)
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	defer tx.Rollback(ctx)
	view, err := readPolicyVersion(ctx, tx, id.TenantID, version)
	if err != nil {
		return AdminPolicyVersion{}, err
	}
	if err := auditPolicyRead(ctx, tx, id, "policy_version_read", at); err != nil {
		return AdminPolicyVersion{}, errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return AdminPolicyVersion{}, err
	}
	return view, nil
}
