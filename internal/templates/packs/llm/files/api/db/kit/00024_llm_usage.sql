-- +goose Up
-- spinup:safe
-- The use record and the reservations of the model client of ADR 0053 section 7.
-- A row of llm_usage is one tenant, one UTC day, one provider, one model, and one
-- purpose. A row of llm_reservations is the reserve of one try that runs now. The
-- tables hold numbers and names. They hold no text of a prompt and no text of an
-- answer. They get no audit trigger (section 7.4). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE llm_usage (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    day date NOT NULL,
    provider text NOT NULL,
    model text NOT NULL,
    purpose text NOT NULL,
    requests bigint NOT NULL DEFAULT 0,
    failures bigint NOT NULL DEFAULT 0,
    input_tokens bigint NOT NULL DEFAULT 0,
    output_tokens bigint NOT NULL DEFAULT 0,
    uncertain_tokens bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, day, provider, model, purpose)
);
CREATE INDEX llm_usage_day_idx ON llm_usage (day);

CREATE TABLE llm_reservations (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    day date NOT NULL,
    provider text NOT NULL,
    model text NOT NULL,
    purpose text NOT NULL,
    tokens bigint NOT NULL CONSTRAINT llm_reservations_tokens_check CHECK (tokens > 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX llm_reservations_tenant_day_idx ON llm_reservations (tenant_id, day);
CREATE INDEX llm_reservations_created_at_idx ON llm_reservations (created_at);

-- +goose Down
-- The old schema has no use record of the model client. Each row is lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no reservations of the model client
DROP TABLE llm_reservations;
-- spinup:allow-destructive the old schema has no use record of the model client
DROP TABLE llm_usage;
