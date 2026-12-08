package policystore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/access"
	"github.com/leileipei/Enterprise_IM/internal/policy"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

func policyReadAuditCount(t *testing.T, conn *pgx.Conn, tenantID, action string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action=$2 AND outcome='allow' AND resource_type='policy_version'`,
		tenantID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func policyStateFingerprint(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var current int
	var versions, rules int
	if err := conn.QueryRow(context.Background(),
		"SELECT current_version FROM policy_current WHERE tenant_id=$1", tenantA).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM policy_versions WHERE tenant_id=$1", tenantA).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM policy_rules WHERE tenant_id=$1", tenantA).Scan(&rules); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("current=%d versions=%d rules=%d", current, versions, rules)
}

func TestCurrentPolicyRulesBeforeAnyPublication(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}

	view, err := svc.CurrentPolicyRules(context.Background(), publisher())
	if err != nil {
		t.Fatal(err)
	}
	if view.Version != 0 || len(view.Rules) != 0 {
		t.Fatalf("unpublished tenant read version=%d rules=%d", view.Version, len(view.Rules))
	}
	if view.Status != "" || view.Reason != "" || view.PublishedByUser != "" || view.PublishedAt != nil {
		t.Fatalf("unpublished tenant reported a header: %+v", view)
	}
	if view.Rules == nil {
		t.Fatal("rules must be non-nil so the wire renders [] rather than null")
	}
	if n := policyReadAuditCount(t, conn, tenantA, "policy_current_read"); n != 1 {
		t.Fatalf("policy_current_read audit rows = %d, want 1", n)
	}
}

func TestCurrentPolicyRulesReturnsLiveSnapshot(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()
	if _, err := svc.Publish(ctx, publisher(), 0,
		[]policy.Rule{isolationRule(), exceptionRule()}, "首版发布"); err != nil {
		t.Fatal(err)
	}

	view, err := svc.CurrentPolicyRules(ctx, publisher())
	if err != nil {
		t.Fatal(err)
	}
	if view.Version != 1 || view.Status != "published" || view.Reason != "首版发布" || view.PublishedByUser != adminA {
		t.Fatalf("live header mismatch: %+v", view)
	}
	if view.PublishedAt == nil || !view.PublishedAt.Equal(at) {
		t.Fatalf("published_at = %v, want %v", view.PublishedAt, at)
	}
	if len(view.Rules) != 2 {
		t.Fatalf("rules = %d, want 2", len(view.Rules))
	}
	// ORDER BY rule_id: exception-1 precedes isolate-1 regardless of publish order.
	if view.Rules[0].ID != "exception-1" || view.Rules[1].ID != "isolate-1" {
		t.Fatalf("rules not ordered by rule_id: %s,%s", view.Rules[0].ID, view.Rules[1].ID)
	}

	isolate := view.Rules[1]
	if isolate.Effect != policy.EffectIsolate || isolate.Action != policy.ActionStartChat ||
		isolate.SourceOrganizationID != orgA || isolate.TargetOrganizationID != orgA2 {
		t.Fatalf("isolate rule fields wrong: %+v", isolate)
	}
	if isolate.Reason != "组织隔离" || !isolate.EffectiveFrom.Equal(at.Add(-time.Hour)) {
		t.Fatalf("isolate rule metadata wrong: %+v", isolate)
	}
	if isolate.EffectiveTo != nil {
		t.Fatalf("isolate rule must have no effective_to, got %v", isolate.EffectiveTo)
	}
	if isolate.SourceMembershipID != "" || isolate.TargetMembershipID != "" ||
		isolate.OverrideRuleID != "" || isolate.RequestedByUserID != "" || isolate.ApprovedByUserID != "" ||
		isolate.CrossLegalApproved || isolate.Bidirectional {
		t.Fatalf("isolate rule reported unset identifiers: %+v", isolate)
	}

	exception := view.Rules[0]
	if exception.Effect != policy.EffectExceptionAllow ||
		exception.SourceMembershipID != adminM || exception.TargetMembershipID != targetM ||
		exception.OverrideRuleID != "isolate-1" ||
		exception.RequestedByUserID != adminA || exception.ApprovedByUserID != adminA {
		t.Fatalf("exception rule fields wrong: %+v", exception)
	}
	if exception.EffectiveTo == nil || !exception.EffectiveTo.Equal(at.Add(time.Hour)) {
		t.Fatalf("exception rule effective_to = %v, want %v", exception.EffectiveTo, at.Add(time.Hour))
	}
	if n := policyReadAuditCount(t, conn, tenantA, "policy_current_read"); n != 1 {
		t.Fatalf("policy_current_read audit rows = %d, want 1", n)
	}
}

func TestPolicyVersionRulesReadsEachVersion(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()
	if _, err := svc.Publish(ctx, publisher(), 0,
		[]policy.Rule{isolationRule()}, "首版发布"); err != nil {
		t.Fatal(err)
	}
	// A publication is a complete snapshot: the exception's override target must
	// be carried along, so version 2 restates the isolation rule it overrides.
	second := exceptionRule()
	second.ID = "exception-2"
	if _, err := svc.Publish(ctx, publisher(), 1,
		[]policy.Rule{isolationRule(), second}, "增补例外"); err != nil {
		t.Fatal(err)
	}

	first, err := svc.PolicyVersionRules(ctx, publisher(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || first.Reason != "首版发布" || len(first.Rules) != 1 || first.Rules[0].ID != "isolate-1" {
		t.Fatalf("published version 1 changed: %+v", first)
	}
	secondView, err := svc.PolicyVersionRules(ctx, publisher(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if secondView.Version != 2 || secondView.Reason != "增补例外" || len(secondView.Rules) != 2 ||
		secondView.Rules[0].ID != "exception-2" || secondView.Rules[1].ID != "isolate-1" {
		t.Fatalf("published version 2 mismatch: %+v", secondView)
	}
	if n := policyReadAuditCount(t, conn, tenantA, "policy_version_read"); n != 2 {
		t.Fatalf("policy_version_read audit rows = %d, want 2", n)
	}
}

func TestPolicyVersionRulesRefusesUnknownAndNonPositiveVersions(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()
	if _, err := svc.Publish(ctx, publisher(), 0,
		[]policy.Rule{isolationRule()}, "首版发布"); err != nil {
		t.Fatal(err)
	}

	for _, version := range []int64{0, -3, 99} {
		if _, err := svc.PolicyVersionRules(ctx, publisher(), version); !errors.Is(err, policystore.ErrPolicyVersionNotFound) {
			t.Fatalf("version %d err = %v, want ErrPolicyVersionNotFound", version, err)
		}
	}
	// A probe that never reaches a row must not leave an audit trail behind.
	if n := policyReadAuditCount(t, conn, tenantA, "policy_version_read"); n != 0 {
		t.Fatalf("probes wrote %d audit rows, want 0", n)
	}
}

func TestPolicyManagementReadsRequireGroupAdmin(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()

	// No grant at all: both read projections must refuse before touching data.
	if _, err := svc.CurrentPolicyRules(ctx, publisher()); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("current read err = %v, want ErrForbidden", err)
	}
	if _, err := svc.PolicyVersionRules(ctx, publisher(), 1); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("version read err = %v, want ErrForbidden", err)
	}
	// A service with no database must refuse rather than panic or fall through.
	bare := policystore.Service{}
	if _, err := bare.CurrentPolicyRules(ctx, publisher()); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("database-less current read err = %v, want ErrForbidden", err)
	}
	if _, err := bare.PolicyVersionRules(ctx, publisher(), 1); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("database-less version read err = %v, want ErrForbidden", err)
	}

	// An organization_admin grant is not a group_admin grant.
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,scope_organization_id,effective_from)
VALUES ('00000000-0000-4000-8000-000000000252',$1,$2,$3,'organization_admin',$4,$5)`,
		tenantA, adminM, orgA, orgA, at.Add(-time.Hour))
	if _, err := svc.CurrentPolicyRules(ctx, publisher()); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("organization_admin read err = %v, want ErrForbidden", err)
	}

	// A revoked group_admin grant is not an active one.
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,status,effective_from)
VALUES ('00000000-0000-4000-8000-000000000254',$1,$2,$3,'group_admin','revoked',$4)`,
		tenantA, adminM, orgA, at.Add(-time.Hour))
	if _, err := svc.CurrentPolicyRules(ctx, publisher()); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("revoked-organization_admin read err = %v, want ErrForbidden", err)
	}
	run(t, conn, "UPDATE admin_grants SET status='revoked' WHERE id='00000000-0000-4000-8000-000000000251'")
	if _, err := svc.CurrentPolicyRules(ctx, publisher()); !errors.Is(err, policystore.ErrForbidden) {
		t.Fatalf("revoked group_admin read err = %v, want ErrForbidden", err)
	}

	if n := policyReadAuditCount(t, conn, tenantA, "policy_current_read"); n != 0 {
		t.Fatalf("refused reads wrote %d current audit rows, want 0", n)
	}
	if n := policyReadAuditCount(t, conn, tenantA, "policy_version_read"); n != 0 {
		t.Fatalf("refused reads wrote %d version audit rows, want 0", n)
	}
}

func TestPolicyManagementReadsDoNotLeakAcrossTenants(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	run(t, conn, `INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from)
VALUES ('00000000-0000-4000-8000-000000000253',$1,$2,$3,'group_admin',$4)`,
		tenantB, otherM, orgB, at.Add(-time.Hour))
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()
	if _, err := svc.Publish(ctx, publisher(), 0,
		[]policy.Rule{isolationRule()}, "首版发布"); err != nil {
		t.Fatal(err)
	}

	bAdmin := access.TrustedIdentity{TenantID: tenantB, UserID: personB, ActingMembershipID: otherM}
	view, err := svc.CurrentPolicyRules(ctx, bAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if view.Version != 0 || len(view.Rules) != 0 {
		t.Fatalf("tenant B saw tenant A's policy: %+v", view)
	}
	if _, err := svc.PolicyVersionRules(ctx, bAdmin, 1); !errors.Is(err, policystore.ErrPolicyVersionNotFound) {
		t.Fatalf("tenant B reading tenant A's version 1 err = %v, want ErrPolicyVersionNotFound", err)
	}
	own, err := svc.CurrentPolicyRules(ctx, publisher())
	if err != nil {
		t.Fatal(err)
	}
	if own.Version != 1 || len(own.Rules) != 1 {
		t.Fatalf("tenant A's live policy changed: %+v", own)
	}
}

func TestPolicyManagementReadsDoNotMutatePolicyState(t *testing.T) {
	conn := db(t)
	seed(t, conn)
	grantPublisher(t, conn)
	svc := policystore.Service{DB: conn, Now: func() time.Time { return at }}
	ctx := context.Background()
	if _, err := svc.Publish(ctx, publisher(), 0,
		[]policy.Rule{isolationRule(), exceptionRule()}, "首版发布"); err != nil {
		t.Fatal(err)
	}

	before := policyStateFingerprint(t, conn)
	for i := 0; i < 3; i++ {
		if _, err := svc.CurrentPolicyRules(ctx, publisher()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PolicyVersionRules(ctx, publisher(), 1); err != nil {
			t.Fatal(err)
		}
	}
	if after := policyStateFingerprint(t, conn); after != before {
		t.Fatalf("reads mutated policy state: %q then %q", before, after)
	}
}
