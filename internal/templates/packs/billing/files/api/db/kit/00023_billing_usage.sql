-- +goose Up
-- spinup:safe
-- The billing extensions of ADR 0052. billing_usage_keys and billing_usage_totals
-- hold the usage that the app records (section 10). billing_hook_events holds the
-- payment events for the hooks of the app (section 13). billing_checkout_sessions
-- holds the one open Checkout session of each tenant and the mark of a paid setup
-- price (section 8.6). It holds no URL of a session. Each table has tenant_id with
-- a foreign key to tenants. The tables get no audit trigger and no truncate
-- trigger (section 10.1). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE billing_usage_keys (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    meter text NOT NULL,
    key text NOT NULL CONSTRAINT billing_usage_keys_key_check CHECK (octet_length(key) BETWEEN 1 AND 200),
    quantity bigint NOT NULL CONSTRAINT billing_usage_keys_quantity_check CHECK (quantity > 0),
    billable boolean NOT NULL,
    used_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, meter, key)
);
CREATE INDEX billing_usage_keys_created_at_idx ON billing_usage_keys (created_at);

CREATE TABLE billing_usage_totals (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    meter text NOT NULL,
    total bigint NOT NULL DEFAULT 0,
    unbilled bigint NOT NULL DEFAULT 0,
    pending bigint NOT NULL DEFAULT 0,
    pending_at timestamptz,
    reported bigint NOT NULL DEFAULT 0,
    unconfirmed bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, meter),
    CONSTRAINT billing_usage_totals_order_check CHECK (reported <= pending AND pending <= total)
);

CREATE TABLE billing_hook_events (
    event_id text PRIMARY KEY,
    type text NOT NULL,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    queued_at timestamptz NOT NULL DEFAULT now(),
    api_version text NOT NULL,
    object jsonb,
    delivered_at timestamptz,
    failed_at timestamptz
);
CREATE INDEX billing_hook_events_open_idx ON billing_hook_events (received_at) WHERE delivered_at IS NULL AND failed_at IS NULL;

CREATE TABLE billing_checkout_sessions (
    tenant_id bigint PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    attempt bigint NOT NULL DEFAULT 0,
    request_digest text NOT NULL DEFAULT '',
    session_id text,
    expires_at timestamptz,
    setup_paid_at timestamptz,
    setup_paid_session text,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
-- The old schema has no usage of the app, no hook events, and no Checkout sessions. Their rows are lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no Checkout sessions
DROP TABLE billing_checkout_sessions;
-- spinup:allow-destructive the old schema has no hook events
DROP TABLE billing_hook_events;
-- spinup:allow-destructive the old schema has no usage totals of the app
DROP TABLE billing_usage_totals;
-- spinup:allow-destructive the old schema has no usage keys of the app
DROP TABLE billing_usage_keys;
