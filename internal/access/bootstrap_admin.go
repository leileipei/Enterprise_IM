package access

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/credential"
)

// bootstrapAdmin limits on the provisioned fields. Tenant and organization are
// named by their codes, which are the natural operator-facing identifiers.
const (
	maxBootstrapTenantCode = 64
	maxBootstrapOrgCode    = 64
)

// ErrBootstrapAlreadyDone reports that the target tenant already has at least one
// administrator. Bootstrapping is a one-shot operation: after the first
// group_admin exists, every further administrator must be granted through the
// management API (GrantAdminRole), never by re-running the bootstrap.
var ErrBootstrapAlreadyDone = errors.New("tenant already has an administrator")

// BootstrapAdminRequest describes the first administrator of a tenant. The tenant
// and the organization must already exist — provisioning a tenant or an
// organization is a separate decision and is not part of bootstrapping.
//
// InitialPassword, when non-empty, also seeds an active password credential so the
// new administrator can authenticate locally without an external provider. It
// stays empty by default, which preserves the original bootstrap shape: identity
// and authority only, no way to log in. An administrator granted later reaches the
// same state through CreateUser, whose InitialPassword field works identically.
type BootstrapAdminRequest struct {
	TenantCode       string
	OrganizationCode string
	GlobalEmployeeNo string
	DisplayName      string
	InitialPassword  string
}

// BootstrapAdminResult carries the identifiers created by a bootstrap run, so the
// operator can verify the result and the audit row can be traced. CredentialSet
// reports whether a password credential was seeded; the secret itself is never
// returned.
type BootstrapAdminResult struct {
	TenantID       string
	OrganizationID string
	UserID         string
	MembershipID   string
	GrantID        string
	CredentialSet  bool
}

// BootstrapGroupAdmin creates the first group administrator of an existing tenant.
// Unlike every other write in this package it takes no TrustedIdentity: there is no
// administrator to authenticate yet, which is exactly the gap it closes. It is
// therefore a privileged local operation and its caller must gate it explicitly
// (the CLI requires an opt-in environment variable); the service itself does not
// read configuration.
//
// It is a business write: the user insert, the primary membership insert, the
// group_admin grant insert, and the audit record share one transaction, and a
// failed audit fails the whole operation (invariant 1). The audit row records the
// newly created administrator as its actor, because that principal is the one the
// operation brought into existence.
//
// The operation is refused (ErrBootstrapAlreadyDone) when the tenant already holds
// any admin_grants row, regardless of its status: a revoked grant still proves the
// tenant was bootstrapped, and a second bootstrap would silently create a second
// root of trust. The tenant row is locked first (SELECT ... FOR UPDATE), so
// concurrent bootstrap runs serialize and the second one observes the grant the
// first one committed.
//
// The organization must be active and must carry an active legal entity, because
// the acting identity resolved by resolve() requires one; a virtual group has no
// legal entity and therefore cannot host an administrator. An unknown, virtual, or
// inactive organization is refused with ErrNotFound or ErrConflict.
//
// The created membership is the user's primary one and the created grant is
// unscoped group_admin, matching the shape GrantAdminRole produces.
//
// InitialPassword is optional. When set it is seeded inside the same transaction
// as the grant, because an administrator with authority but no credential cannot
// reach the management API that would create one — the two halves of the bootstrap
// must succeed or fail together. The password is hashed before the transaction
// opens so PBKDF2 work does not hold row locks, and, as in CreateUser, the
// credential insert needs no separate audit row: one business action, one audit
// record. When it is empty the run behaves exactly as before and creates no
// credential.
func (s Service) BootstrapGroupAdmin(ctx context.Context, req BootstrapAdminRequest) (BootstrapAdminResult, error) {
	var result BootstrapAdminResult
	if s.DB == nil {
		return result, ErrInvalidIdentity
	}
	req.TenantCode = strings.TrimSpace(req.TenantCode)
	req.OrganizationCode = strings.TrimSpace(req.OrganizationCode)
	req.GlobalEmployeeNo = strings.TrimSpace(req.GlobalEmployeeNo)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if req.TenantCode == "" || req.OrganizationCode == "" || req.GlobalEmployeeNo == "" || req.DisplayName == "" ||
		len(req.TenantCode) > maxBootstrapTenantCode || len(req.OrganizationCode) > maxBootstrapOrgCode ||
		len(req.GlobalEmployeeNo) > maxCreateUserEmployeeNo || len(req.DisplayName) > maxCreateUserDisplayNam ||
		strings.ContainsRune(req.TenantCode, 0) || strings.ContainsRune(req.OrganizationCode, 0) ||
		strings.ContainsRune(req.GlobalEmployeeNo, 0) || strings.ContainsRune(req.DisplayName, 0) {
		return result, ErrInvalidRequest
	}
	// The password is deliberately not trimmed: surrounding whitespace is part of
	// the secret the operator chose. Same floor and same shape as CreateUser.
	if req.InitialPassword != "" && len(req.InitialPassword) < MinPasswordLength {
		return result, ErrPasswordTooShort
	}
	// Hash outside the transaction so PBKDF2 work does not hold row locks.
	var secretHash string
	if req.InitialPassword != "" {
		hash, err := credential.HashPassword(req.InitialPassword)
		if err != nil {
			return result, err
		}
		secretHash = hash
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()

	// Lock the tenant row so two concurrent bootstraps serialize; the second one
	// then sees the grant the first one committed.
	var tenantID string
	var tenantStatus string
	err = tx.QueryRow(ctx, `
SELECT id,status FROM tenants WHERE code=$1 FOR UPDATE`, req.TenantCode).
		Scan(&tenantID, &tenantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if tenantStatus != "active" {
		return result, ErrConflict
	}
	result.TenantID = tenantID

	// One-shot guard: any grant row at all, including a revoked one, means this
	// tenant was already bootstrapped.
	var granted bool
	if err := tx.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM admin_grants WHERE tenant_id=$1)", tenantID).Scan(&granted); err != nil {
		return result, err
	}
	if granted {
		return result, ErrBootstrapAlreadyDone
	}

	// The organization must be active and carry an active legal entity; the inner
	// join also excludes virtual groups, which have no legal entity.
	var organizationID, orgStatus, legalStatus string
	err = tx.QueryRow(ctx, `
SELECT o.id,o.status,l.status FROM organizations o
JOIN legal_entities l ON l.tenant_id=o.tenant_id AND l.id=o.legal_entity_id
WHERE o.tenant_id=$1 AND o.code=$2`, tenantID, req.OrganizationCode).
		Scan(&organizationID, &orgStatus, &legalStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if orgStatus != "active" || legalStatus != "active" {
		return result, ErrConflict
	}
	result.OrganizationID = organizationID

	// The employee number must be free within the tenant.
	var taken bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id=$1 AND global_employee_no=$2)`,
		tenantID, req.GlobalEmployeeNo).Scan(&taken); err != nil {
		return result, err
	}
	if taken {
		return result, ErrEmployeeNoTaken
	}

	if err := tx.QueryRow(ctx, `
INSERT INTO users (id,tenant_id,global_employee_no,display_name,status)
VALUES (gen_random_uuid(),$1,$2,$3,'active') RETURNING id`,
		tenantID, req.GlobalEmployeeNo, req.DisplayName).Scan(&result.UserID); err != nil {
		if isUniqueViolation(err) {
			return result, ErrEmployeeNoTaken
		}
		return result, err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO user_organizations (id,tenant_id,user_id,organization_id,effective_from,is_primary,status)
VALUES (gen_random_uuid(),$1,$2,$3,$4,true,'active') RETURNING id`,
		tenantID, result.UserID, organizationID, at).Scan(&result.MembershipID); err != nil {
		return result, err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO admin_grants (id,tenant_id,membership_id,membership_organization_id,role,effective_from)
VALUES (gen_random_uuid(),$1,$2,$3,'group_admin',$4) RETURNING id`,
		tenantID, result.MembershipID, organizationID, at).Scan(&result.GrantID); err != nil {
		return result, err
	}
	// The user was inserted above, so the (tenant_id,user_id,kind) key cannot
	// already be present; a plain insert is the honest statement of that.
	if secretHash != "" {
		if _, err := tx.Exec(ctx, `
INSERT INTO user_credentials (tenant_id,user_id,kind,secret_hash,status,failed_attempts,locked_until,password_updated_at,updated_at)
VALUES ($1,$2,'password',$3,'active',0,NULL,$4,$4)`,
			tenantID, result.UserID, secretHash, at); err != nil {
			return result, err
		}
		result.CredentialSet = true
	}

	// The actor is the administrator this run created: no principal existed before.
	created := TrustedIdentity{TenantID: tenantID, UserID: result.UserID, ActingMembershipID: result.MembershipID}
	if err := audit(ctx, tx, created, "bootstrap_admin", "admin_grant", result.GrantID, "allow", "bootstrap", at); err != nil {
		return BootstrapAdminResult{}, errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return BootstrapAdminResult{}, err
	}
	return result, nil
}
