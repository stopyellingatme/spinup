-- +goose Up
-- spinup:safe
-- The number orders of ADR 0054 section 6. One row is one purchase of a number
-- for a tenant. The key of an order is unique in its tenant, and a live order
-- holds its number away from each other order. The foreign key has no
-- ON DELETE CASCADE: a delete of a tenant with an order row fails, so the app
-- releases the numbers first (section 6.3). The table has no prune (section 6.4)
-- and no audit trigger (section 6.8). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE sms_number_orders (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    key text NOT NULL CONSTRAINT sms_number_orders_key_check CHECK (octet_length(key) BETWEEN 1 AND 200),
    number text NOT NULL CONSTRAINT sms_number_orders_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    status text NOT NULL CONSTRAINT sms_number_orders_status_check
        CHECK (status IN ('started', 'bought', 'failed', 'unknown', 'releasing', 'released')),
    code text NOT NULL DEFAULT '',
    provider_id text NOT NULL DEFAULT '',
    claim_tag text NOT NULL CONSTRAINT sms_number_orders_claim_tag_check CHECK (claim_tag ~ '^order-[0-9a-f]{32}$'),
    inbound_url text NOT NULL CONSTRAINT sms_number_orders_inbound_url_check CHECK (inbound_url <> ''),
    sent_at timestamptz,
    alerted_at timestamptz,
    calls_routed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_number_orders_key_unique UNIQUE (tenant_id, key)
);
CREATE UNIQUE INDEX sms_number_orders_live_number_idx ON sms_number_orders (number)
    WHERE status IN ('started', 'bought', 'unknown', 'releasing');
CREATE INDEX sms_number_orders_open_idx ON sms_number_orders (updated_at)
    WHERE status IN ('started', 'unknown', 'releasing');

-- +goose Down
-- The old schema has no number orders. Each order row is lost, and the numbers stay at the vendor.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no number orders
DROP TABLE sms_number_orders;
