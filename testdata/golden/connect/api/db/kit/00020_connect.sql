-- +goose Up
-- spinup:safe
-- The connected accounts of ADR 0049 section 2. A row is one grant of a tenant at
-- an outside service. The two token columns hold values of crypt.Seal (ADR 0048).
-- A table of the app references a connection with the composite key
-- (tenant_id, id). The tables get no audit trigger: the module writes its own
-- events (section 10). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE connect_connections (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    provider text NOT NULL CONSTRAINT connect_connections_provider_check CHECK (provider ~ '^[a-z][a-z0-9_]{0,31}$'),
    account_id text NOT NULL CONSTRAINT connect_connections_account_id_check CHECK (octet_length(account_id) BETWEEN 1 AND 200),
    account_label text NOT NULL DEFAULT '' CONSTRAINT connect_connections_account_label_check CHECK (octet_length(account_label) <= 200),
    scopes text[] NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'active' CONSTRAINT connect_connections_status_check
        CHECK (status IN ('active', 'needs_reconnect', 'revoked')),
    reason text NOT NULL DEFAULT '' CONSTRAINT connect_connections_reason_check CHECK (reason ~ '^([a-z][a-z0-9_]{0,63})?$'),
    generation bigint NOT NULL DEFAULT 1,
    access_token text,
    refresh_token text,
    expires_at timestamptz,
    retry_at timestamptz,
    connected_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    refreshed_at timestamptz,
    CONSTRAINT connect_connections_account_key UNIQUE (tenant_id, provider, account_id),
    CONSTRAINT connect_connections_tenant_id_id_key UNIQUE (tenant_id, id),
    CONSTRAINT connect_connections_active_check CHECK (status <> 'active' OR access_token IS NOT NULL),
    CONSTRAINT connect_connections_tokens_check CHECK (status = 'active' OR (access_token IS NULL AND refresh_token IS NULL))
);
CREATE INDEX connect_connections_account_idx ON connect_connections (account_id, provider);

-- One row for each open authorization flow. The row holds the SHA-256 digest of
-- the state, not the state. The verifier is a value of crypt.Seal.
CREATE TABLE connect_states (
    state_digest bytea PRIMARY KEY CONSTRAINT connect_states_digest_check CHECK (octet_length(state_digest) = 32),
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider text NOT NULL,
    verifier text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL
);
CREATE INDEX connect_states_user_idx ON connect_states (user_id, tenant_id, provider);

-- +goose Down
-- The old schema has no connected accounts. Each connection and each open flow is lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no connected accounts
DROP TABLE connect_states;
DROP TABLE connect_connections;
