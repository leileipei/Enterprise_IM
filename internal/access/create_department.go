package access

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// createDepartment limits on the department fields. They mirror the column
// shapes: code is an organisation-internal identifier, name is display text.
const (
	maxCreateDepartmentCode = 64
	maxCreateDepartmentName = 200
)

// ErrDepartmentCodeTaken reports a department code already used within the
// target organisation. The UNIQUE (tenant, organization, code) constraint is the
// backstop; this is the clean path.
var ErrDepartmentCodeTaken = errors.New("department code already in use")

// CreateDepartmentRequest describes a department an administrator creates inside
// an existing organization. Code identifies the department within its
// organization; ParentID is optional and, when set, must name an active
// department of the same organization.
type CreateDepartmentRequest struct {
	OrganizationID string
	Code           string
	Name           string
	ParentID       string
}

// CreateDepartment creates one department inside an existing organization. It is
// a business write: the departments insert and its audit record share one
// transaction (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes: the acting identity must hold grants covering the target
// organization. The organization must be active, must not be a virtual group
// (such an organization can never hold members and therefore could never hold an
// assignable department), and must be within the acting scope; an organization
// outside those bounds is hidden rather than disclosed (ErrNotFound).
//
// A department code already used in the target organization is refused
// (ErrDepartmentCodeTaken) before insert, and the table's UNIQUE constraint
// remains the authoritative backstop for any residual race. A code is unique per
// organization, so the same code may exist in another organization.
//
// There is no row to lock on this path: the new department does not exist yet,
// so the database constraints are the independent line of defence (invariant 3).
// Renaming, disabling, and re-parenting are separate operations.
func (s Service) CreateDepartment(ctx context.Context, id TrustedIdentity, req CreateDepartmentRequest) (string, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return "", ErrInvalidIdentity
	}
	req.OrganizationID = strings.TrimSpace(req.OrganizationID)
	req.Code = strings.TrimSpace(req.Code)
	req.Name = strings.TrimSpace(req.Name)
	req.ParentID = strings.TrimSpace(req.ParentID)
	// A NUL byte cannot be stored in a text column; refusing it here keeps a
	// malformed request a 400 instead of a database failure surfaced as 503.
	if req.OrganizationID == "" || req.Code == "" || req.Name == "" ||
		len(req.Code) > maxCreateDepartmentCode || len(req.Name) > maxCreateDepartmentName ||
		strings.ContainsRune(req.Code, 0) || strings.ContainsRune(req.Name, 0) {
		return "", ErrInvalidRequest
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return "", deny(ctx, tx, id, "department_create", "department", nil, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return "", err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return "", deny(ctx, tx, id, "department_create", "department", nil, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return "", err
		}
	}
	if g.empty() {
		return "", deny(ctx, tx, id, "department_create", "department", nil, "not_visible", at, ErrNotFound)
	}

	// The target organization must be active, non-virtual, and within scope.
	var orgActive bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2 AND status='active' AND org_type <> 'virtual_group')`,
		id.TenantID, req.OrganizationID).Scan(&orgActive); err != nil {
		return "", err
	}
	if !orgActive || !g.allows(req.OrganizationID) {
		return "", deny(ctx, tx, id, "department_create", "department", nil, "org_not_visible", at, ErrNotFound)
	}

	// An explicit parent must be an active department of the same organization;
	// the composite foreign key enforces the organization match, and an unknown,
	// foreign, or disabled parent is refused rather than disclosed.
	var parentArg any
	if req.ParentID != "" {
		var parentStatus string
		err = tx.QueryRow(ctx, `
SELECT status FROM departments WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
			id.TenantID, req.OrganizationID, req.ParentID).Scan(&parentStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", deny(ctx, tx, id, "department_create", "department", nil, "parent_not_found", at, ErrNotFound)
		}
		if err != nil {
			return "", err
		}
		if parentStatus != "active" {
			return "", deny(ctx, tx, id, "department_create", "department", nil, "parent_not_active", at, ErrConflict)
		}
		parentArg = req.ParentID
	}

	// The code must be free within the organization. The UNIQUE constraint covers
	// every row regardless of status, so the pre-check must as well.
	var taken bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM departments WHERE tenant_id=$1 AND organization_id=$2 AND code=$3)`,
		id.TenantID, req.OrganizationID, req.Code).Scan(&taken); err != nil {
		return "", err
	}
	if taken {
		return "", deny(ctx, tx, id, "department_create", "department", nil, "department_code_taken", at, ErrDepartmentCodeTaken)
	}

	var departmentID string
	err = tx.QueryRow(ctx, `
INSERT INTO departments (id,tenant_id,organization_id,parent_id,code,name,status)
VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,'active') RETURNING id`,
		id.TenantID, req.OrganizationID, parentArg, req.Code, req.Name).Scan(&departmentID)
	if err != nil {
		if isUniqueViolation(err) {
			return "", deny(ctx, tx, id, "department_create", "department", nil, "department_code_taken", at, ErrDepartmentCodeTaken)
		}
		return "", err
	}
	if err := audit(ctx, tx, id, "department_create", "department", departmentID, "allow", "scope_granted", at); err != nil {
		return "", errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return departmentID, nil
}
