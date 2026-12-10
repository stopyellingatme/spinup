-- +goose Up
-- spinup:safe
-- The event store of the webhooks module (ADR 0044 section 5). Each row is one
-- vendor event with a valid signature. The pair (source, event_key) is unique,
-- so a second copy of an event makes no row. The prune removes the payload of a
-- finished event and keeps the row (section 5.8). The table gets no audit
-- trigger (section 5.6). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE webhook_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source text NOT NULL CONSTRAINT webhook_events_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    event_key text NOT NULL CONSTRAINT webhook_events_event_key_check CHECK (octet_length(event_key) BETWEEN 1 AND 200),
    event_type text NOT NULL DEFAULT '' CONSTRAINT webhook_events_event_type_check CHECK (octet_length(event_type) <= 100),
    tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE,
    payload bytea,
    status text NOT NULL DEFAULT 'pending' CONSTRAINT webhook_events_status_check
        CHECK (status IN ('pending', 'done', 'failed', 'unresolved', 'ignored')),
    attempts integer NOT NULL DEFAULT 0,
    last_error_code text NOT NULL DEFAULT '' CONSTRAINT webhook_events_last_error_code_check
        CHECK (last_error_code ~ '^([a-z][a-z0-9_]{0,63})?$'),
    last_error text NOT NULL DEFAULT '' CONSTRAINT webhook_events_last_error_check CHECK (octet_length(last_error) <= 200),
    received_at timestamptz NOT NULL DEFAULT now(),
    queued_at timestamptz NOT NULL DEFAULT now(),
    processed_at timestamptz,
    CONSTRAINT webhook_events_source_event_key_key UNIQUE (source, event_key),
    CONSTRAINT webhook_events_pending_payload_check CHECK (status <> 'pending' OR payload IS NOT NULL)
);
CREATE INDEX webhook_events_open_idx ON webhook_events (status, id) WHERE status IN ('pending', 'failed', 'unresolved');
CREATE INDEX webhook_events_tenant_id_idx ON webhook_events (tenant_id, id) WHERE tenant_id IS NOT NULL;
CREATE INDEX webhook_events_payload_idx ON webhook_events (received_at) WHERE payload IS NOT NULL;

-- +goose Down
-- The old schema has no event store. Each stored event is lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no event store
DROP TABLE webhook_events;
