package access

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leileipei/Enterprise_IM/internal/credential"
)

// createUser limits on the provisioned fields. They mirror the column shapes
// and the identifier bounds the login surface already applies.
const (
	maxCreateUserEmployeeNo = 128
	maxCreateUserDisplayNam = 200
	maxCreateUserTitle      = 100
)

var (
	// ErrInvalidRequest reports a malformed provisioning request (missing or
	// over-long fields). It is a client error, mapped to 400 at the endpoint.
	ErrInvalidRequest = errors.New("invalid create user request")
	// ErrEmployeeNoTaken reports a global employee number already used within the
	// acting tenant. The unique constraint is the backstop; this is the clean path.
	ErrEmployeeNoTaken = errors.New("employee number already in use")
)

// CreateUserRequest describes a user an administrator provisions into the group.
// OrganizationID selects the organization the user joins; the acting
// administrator must hold grants covering it. InitialPassword, when non-empty,
// also creates an active password credential so the new user can log in locally.
type CreateUserRequest struct {
	OrganizationID   string
	GlobalEmployeeNo string
	DisplayName      string
	Title            string
	InitialPassword  string
}

// CreateUser provisions a user with exactly one active organization membership
// and, optionally, an initial password credential. It is a business write: the
// user insert, the membership insert, the optional credential insert, and the
// audit record share one transaction, and a failed audit fails the whole
// operation (invariant 1).
//
// Authorization follows the same lock-then-recheck grant resolution as the other
// administrative writes: the acting identity must be valid and hold grants that
// cover the target organization, or the attempt is denied and audited. The
// target organization must be active and belong to the acting tenant. A global
// employee number already used in the tenant is refused (ErrEmployeeNoTaken).
func (s Service) CreateUser(ctx context.Context, id TrustedIdentity, req CreateUserRequest) (string, error) {
	if s.DB == nil || id.TenantID == "" || id.UserID == "" || id.ActingMembershipID == "" {
		return "", ErrInvalidIdentity
	}
	req.OrganizationID = strings.TrimSpace(req.OrganizationID)
	req.GlobalEmployeeNo = strings.TrimSpace(req.GlobalEmployeeNo)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.Title = strings.TrimSpace(req.Title)
	if req.OrganizationID == "" || req.GlobalEmployeeNo == "" || req.DisplayName == "" ||
		len(req.GlobalEmployeeNo) > maxCreateUserEmployeeNo ||
		len(req.DisplayName) > maxCreateUserDisplayNam ||
		len(req.Title) > maxCreateUserTitle {
		return "", ErrInvalidRequest
	}
	if req.InitialPassword != "" && len(req.InitialPassword) < MinPasswordLength {
		return "", ErrPasswordTooShort
	}
	// Hash outside the transaction so PBKDF2 work does not hold row locks.
	var secretHash string
	if req.InitialPassword != "" {
		hash, err := credential.HashPassword(req.InitialPassword)
		if err != nil {
			return "", err
		}
		secretHash = hash
	}

	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	at := s.currentTime()
	g, err := s.resolve(ctx, tx, id, at)
	if errors.Is(err, ErrInvalidIdentity) {
		return "", deny(ctx, tx, id, "user_create", "user", nil, "invalid_identity", at, ErrInvalidIdentity)
	}
	if err != nil {
		return "", err
	}
	// resolve can wait on a concurrent grant update; recheck with a fresh time.
	if fresh := s.currentTime(); fresh.After(at) {
		at = fresh
		g, err = s.resolve(ctx, tx, id, at)
		if errors.Is(err, ErrInvalidIdentity) {
			return "", deny(ctx, tx, id, "user_create", "user", nil, "invalid_identity", at, ErrInvalidIdentity)
		}
		if err != nil {
			return "", err
		}
	}

	// The target organization must be active and within the acting scope.
	var orgActive bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2 AND status='active')`,
		id.TenantID, req.OrganizationID).Scan(&orgActive); err != nil {
		return "", err
	}
	if !orgActive || !g.allows(req.OrganizationID) {
		return "", deny(ctx, tx, id, "user_create", "organization", req.OrganizationID, "not_visible", at, ErrNotFound)
	}

	// The employee number must be free within the tenant.
	var taken bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id=$1 AND global_employee_no=$2)`,
		id.TenantID, req.GlobalEmployeeNo).Scan(&taken); err != nil {
		return "", err
	}
	if taken {
		return "", deny(ctx, tx, id, "user_create", "user", nil, "employee_no_taken", at, ErrEmployeeNoTaken)
	}

	var userID string
	if err := tx.QueryRow(ctx, `
INSERT INTO users (id, tenant_id, global_employee_no, display_name, status)
VALUES (gen_random_uuid(), $1, $2, $3, 'active') RETURNING id`,
		id.TenantID, req.GlobalEmployeeNo, req.DisplayName).Scan(&userID); err != nil {
		if isUniqueViolation(err) {
			return "", deny(ctx, tx, id, "user_create", "user", nil, "employee_no_taken", at, ErrEmployeeNoTaken)
		}
		return "", err
	}

	var titleArg any
	if req.Title != "" {
		titleArg = req.Title
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO user_organizations (id, tenant_id, user_id, organization_id, title, effective_from, is_primary, status)
VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, true, 'active')`,
		id.TenantID, userID, req.OrganizationID, titleArg, at); err != nil {
		return "", err
	}

	if secretHash != "" {
		if _, err := tx.Exec(ctx, `
INSERT INTO user_credentials (tenant_id, user_id, kind, secret_hash, status, failed_attempts, locked_until, password_updated_at, updated_at)
VALUES ($1, $2, 'password', $3, 'active', 0, NULL, $4, $4)`,
			id.TenantID, userID, secretHash, at); err != nil {
			return "", err
		}
	}

	if err := audit(ctx, tx, id, "user_create", "user", userID, "allow", "scope_granted", at); err != nil {
		return "", errors.Join(ErrAuditUnavailable, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return userID, nil
}

// isUniqueViolation reports a PostgreSQL unique-violation error (SQLSTATE 23505),
// used to turn a raced duplicate employee number into ErrEmployeeNoTaken.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
