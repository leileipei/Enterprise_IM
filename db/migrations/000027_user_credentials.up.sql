BEGIN;

-- user_credentials stores locally managed authentication secrets, one row per
-- user per credential kind. It backs system-owned accounts that do not rely on
-- an external OIDC provider. secret_hash holds a self-describing encoded
-- digest (algorithm, iteration count, salt, digest) and is never returned to
-- clients. The lock columns (failed_attempts, locked_until) are schema-only in
-- this migration; the login lockout logic that reads and advances them lands in
-- the local-authentication increment.
CREATE TABLE user_credentials (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL,
    user_id uuid NOT NULL,
    kind text NOT NULL DEFAULT 'password' CHECK (kind IN ('password')),
    secret_hash text NOT NULL CHECK (length(btrim(secret_hash)) > 0),
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'locked')),
    failed_attempts integer NOT NULL DEFAULT 0 CHECK (failed_attempts >= 0),
    locked_until timestamptz,
    password_updated_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, user_id, kind),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users(tenant_id, id)
);

CREATE INDEX user_credentials_user_idx ON user_credentials (tenant_id, user_id);

COMMIT;