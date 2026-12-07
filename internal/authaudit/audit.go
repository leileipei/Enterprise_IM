// Package authaudit records authentication attempts for system-owned accounts
// into the auth_events table. The operator-managed audit_events table cannot
// hold these attempts because it requires a non-null acting principal, while a
// login attempt is often anonymous; auth_events is the dedicated table for that
// anonymous, outcome-oriented record (migration 000028).
//
// This increment is a recording primitive only. Nothing in the running server
// records an auth event yet: the HTTP login endpoint that performs a local
// login, maps its result to an Outcome, and calls Record lands in the following
// increment. Record never opens or commits a transaction — the caller owns the
// transaction boundary — so the endpoint increment can decide whether audit and
// any surrounding write share one transaction.
package authaudit

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrInvalidEvent reports an event the recorder refuses to write: a missing
// transaction, tenant, attempted account, or an unknown outcome. It is a
// programming error, not a client-facing condition.
var ErrInvalidEvent = errors.New("invalid auth event")

// Outcome classifies a recorded authentication attempt. The vocabulary mirrors
// the outcomes the local authentication core can produce; the mapping from a
// concrete error to an Outcome is owned by the caller (the login endpoint), not
// by this package, which stays decoupled from any specific provider.
type Outcome string

const (
	// OutcomeSuccess is a credential that verified and an identity that resolved.
	OutcomeSuccess Outcome = "success"
	// OutcomeInvalidCredentials covers unknown tenant, unknown account, missing
	// credential, and wrong password — outcomes that must not confirm existence.
	OutcomeInvalidCredentials Outcome = "invalid_credentials"
	// OutcomeDisabled is a frozen/departed user or a disabled credential.
	OutcomeDisabled Outcome = "disabled"
	// OutcomeLocked is a credential whose lockout window has not elapsed.
	OutcomeLocked Outcome = "locked"
	// OutcomeUnavailable is a stored credential that could not be evaluated; a
	// server-side condition rather than a rejected attempt.
	OutcomeUnavailable Outcome = "unavailable"
)

func (o Outcome) valid() bool {
	switch o {
	case OutcomeSuccess, OutcomeInvalidCredentials, OutcomeDisabled, OutcomeLocked, OutcomeUnavailable:
		return true
	}
	return false
}

// Event is one authentication attempt to record. UserID is the resolved account
// and may be empty when the attempted account does not resolve; the attempted
// account is always identified by AttemptedEmployeeNo so unknown-account probing
// is still auditable.
type Event struct {
	TenantID            string
	UserID              string
	AttemptedEmployeeNo string
	Outcome             Outcome
}

// Record writes one authentication event within the caller's transaction. It
// validates the event before writing and lets database constraints (the outcome
// CHECK and the tenant-consistent user_id foreign key) remain the final line of
// defense. A nil transaction or an invalid event is ErrInvalidEvent; a database
// failure is returned as-is so the caller can roll back.
func Record(ctx context.Context, tx pgx.Tx, ev Event) error {
	if tx == nil {
		return ErrInvalidEvent
	}
	if ev.TenantID == "" || strings.TrimSpace(ev.AttemptedEmployeeNo) == "" || !ev.Outcome.valid() {
		return ErrInvalidEvent
	}
	var userID any
	if ev.UserID != "" {
		userID = ev.UserID
	}
	_, err := tx.Exec(ctx, `
INSERT INTO auth_events (tenant_id, user_id, attempted_employee_no, outcome)
VALUES ($1, $2, $3, $4)`,
		ev.TenantID, userID, ev.AttemptedEmployeeNo, string(ev.Outcome))
	return err
}
