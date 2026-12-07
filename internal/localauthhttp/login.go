// Package localauthhttp serves the HTTP login surface for system-owned local
// accounts. It is the issue side of local authentication: a client posts a
// tenant, employee number, and password; the handler authenticates via the
// local authentication core, records the attempt to auth_events, and on success
// mints a local access token.
//
// This increment is a building block only and is deliberately not wired into
// the running server: nothing mounts this handler and no token it issues is yet
// accepted by a protected route. Composing a local/OIDC authenticator, loading
// the signing key from the environment, and mounting the endpoint behind an
// IM_LOCAL_AUTH_ENABLED flag land in the following increment.
//
// Security posture of this handler:
//   - Every credential failure (unknown account, wrong password, disabled,
//     locked) returns the same generic 401 so the response never confirms or
//     denies account existence or state; the precise outcome is recorded only in
//     auth_events.
//   - Audit is best effort: a failed auth_events write is logged and never
//     changes the login outcome (the login endpoint is not a business write).
//   - The endpoint is rate limited before any credential work.
package localauthhttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leileipei/Enterprise_IM/internal/authaudit"
	"github.com/leileipei/Enterprise_IM/internal/credential"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
)

var errInvalidRateLimit = errors.New("invalid rate limit configuration")

const (
	// maxLoginBodyBytes bounds the request body before JSON parsing; a login
	// request is three short fields and never approaches this.
	maxLoginBodyBytes = 4096
	// maxIdentifierBytes bounds the tenant and employee-number fields.
	maxIdentifierBytes = 128
)

// LocalAuthenticator authenticates a local credential and resolves the identity.
// It is satisfied by localauth.Service.
type LocalAuthenticator interface {
	Login(ctx context.Context, tenantID, globalEmployeeNo, password string) (localauth.AuthenticatedIdentity, error)
}

// TokenIssuer mints an access token for an authenticated identity and returns
// the token together with its expiry. It is satisfied by *localauthtoken.Signer.
type TokenIssuer interface {
	Issue(ctx context.Context, identity localauth.AuthenticatedIdentity) (string, time.Time, error)
}

// DB supplies the tenant-resolution read and the audit transaction. It is
// satisfied by *pgxpool.Pool and *pgx.Conn.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Handler serves the local login endpoint. All four dependencies are required;
// a nil dependency makes the handler fail closed with 503 rather than panic.
type Handler struct {
	DB      DB
	Auth    LocalAuthenticator
	Issuer  TokenIssuer
	Limiter RateLimiter
}

type loginRequest struct {
	Tenant     string `json:"tenant"`
	EmployeeNo string `json:"employee_no"`
	Password   string `json:"password"`
}

type loginResponse struct {
	AccessToken string    `json:"access_token"`
	TokenType   string    `json:"token_type"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// ServeHTTP authenticates one login attempt. It is path-agnostic; the caller
// (a router or mount) decides which path reaches it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil || h.Auth == nil || h.Issuer == nil || h.Limiter == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.Limiter.Allow(clientKey(r)) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "too_many_requests")
		return
	}
	req, ok := readLoginRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tenantID, ok := h.resolveTenant(ctx, w, req.Tenant)
	if !ok {
		return
	}
	identity, err := h.Auth.Login(ctx, tenantID, req.EmployeeNo, req.Password)
	h.recordBestEffort(ctx, authaudit.Event{
		TenantID:            tenantID,
		UserID:              resolvedUserID(identity, err),
		AttemptedEmployeeNo: req.EmployeeNo,
		Outcome:             mapOutcome(err),
	})
	if err != nil {
		if errors.Is(err, localauth.ErrCredentialUnavailable) {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable")
			return
		}
		// invalid_credentials / disabled / locked: one generic 401, no state leak.
		writeError(w, http.StatusUnauthorized, "authentication_failed")
		return
	}
	token, expiresAt, err := h.Issuer.Issue(ctx, identity)
	if err != nil {
		slog.ErrorContext(ctx, "local login token issuance failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "service_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, loginResponse{AccessToken: token, TokenType: "Bearer", ExpiresAt: expiresAt})
}

// resolveTenant maps a tenant code to its id. An unknown code is refused as a
// generic 401 without confirming existence and is not auditable (auth_events
// requires a tenant id), so it is only logged.
func (h *Handler) resolveTenant(ctx context.Context, w http.ResponseWriter, code string) (string, bool) {
	var tenantID string
	err := h.DB.QueryRow(ctx, "SELECT id FROM tenants WHERE code=$1", code).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		slog.WarnContext(ctx, "login attempt for unknown tenant", "tenant_code", code)
		writeError(w, http.StatusUnauthorized, "authentication_failed")
		return "", false
	}
	if err != nil {
		slog.ErrorContext(ctx, "tenant resolution failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "service_unavailable")
		return "", false
	}
	return tenantID, true
}

// recordBestEffort writes one auth event in its own transaction and never fails
// the login: a refused or broken audit write is logged, not surfaced. This is
// the chosen policy for the login surface (audit failure does not block login).
func (h *Handler) recordBestEffort(ctx context.Context, ev authaudit.Event) {
	tx, err := h.DB.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "auth audit begin failed", "error", err, "outcome", string(ev.Outcome))
		return
	}
	defer tx.Rollback(ctx)
	if err := authaudit.Record(ctx, tx, ev); err != nil {
		slog.WarnContext(ctx, "auth audit record failed", "error", err, "outcome", string(ev.Outcome))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.WarnContext(ctx, "auth audit commit failed", "error", err, "outcome", string(ev.Outcome))
	}
}

func readLoginRequest(w http.ResponseWriter, r *http.Request) (loginRequest, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLoginBodyBytes+1))
	if err != nil || len(body) > maxLoginBodyBytes {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return loginRequest{}, false
	}
	var req loginRequest
	if json.Unmarshal(body, &req) != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return loginRequest{}, false
	}
	req.Tenant = strings.TrimSpace(req.Tenant)
	req.EmployeeNo = strings.TrimSpace(req.EmployeeNo)
	if req.Tenant == "" || req.EmployeeNo == "" || req.Password == "" ||
		len(req.Tenant) > maxIdentifierBytes || len(req.EmployeeNo) > maxIdentifierBytes ||
		len(req.Password) > credential.MaxPasswordBytes {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return loginRequest{}, false
	}
	return req, true
}

func mapOutcome(err error) authaudit.Outcome {
	switch {
	case err == nil:
		return authaudit.OutcomeSuccess
	case errors.Is(err, localauth.ErrInvalidCredentials):
		return authaudit.OutcomeInvalidCredentials
	case errors.Is(err, localauth.ErrAccountDisabled):
		return authaudit.OutcomeDisabled
	case errors.Is(err, localauth.ErrAccountLocked):
		return authaudit.OutcomeLocked
	case errors.Is(err, localauth.ErrCredentialUnavailable):
		return authaudit.OutcomeUnavailable
	default:
		return authaudit.OutcomeUnavailable
	}
}

func resolvedUserID(identity localauth.AuthenticatedIdentity, err error) string {
	if err != nil {
		return ""
	}
	return identity.UserID
}

// clientKey derives the rate-limit key from the direct peer address. Behind a
// reverse proxy this is the proxy; honoring X-Forwarded-For requires
// trusted-proxy configuration and is a later hardening.
func clientKey(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
