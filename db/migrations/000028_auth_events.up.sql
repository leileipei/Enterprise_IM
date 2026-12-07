BEGIN;

-- auth_events records authentication attempts for system-owned accounts, which
-- the operator-managed audit_events table cannot hold: audit_events requires a
-- non-null acting principal (actor_user_id, acting_membership_id) and models an
-- authenticated operator acting on a resource, whereas a login attempt is often
-- anonymous (unknown account, wrong password, lockout). user_id is the resolved
-- account when it exists and NULL when the attempted account does not resolve,
-- so unknown-account probing is still recorded via attempted_employee_no. The
-- composite foreign key keeps a resolved user_id tenant-consistent and is
-- skipped (MATCH SIMPLE) while user_id is NULL.
CREATE TABLE auth_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    user_id uuid,
    attempted_employee_no text NOT NULL CHECK (length(btrim(attempted_employee_no)) > 0),
    outcome text NOT NULL CHECK (outcome IN ('success', 'invalid_credentials', 'disabled', 'locked', 'unavailable')),
    occurred_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users(tenant_id, id)
);

CREATE INDEX auth_events_tenant_time ON auth_events (tenant_id, occurred_at DESC);
CREATE INDEX auth_events_account_time ON auth_events (tenant_id, attempted_employee_no, occurred_at DESC);

COMMIT;