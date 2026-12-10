-- +goose Up
-- spinup:safe
-- The texts of ADR 0050 section 8. sms_numbers holds the sender numbers of each
-- tenant. sms_consent is the append-only consent ledger: a trigger gives each row
-- its ID under a lock for the tenant and the number, so the order of the IDs is
-- the order of the commits (section 6.8), and a second trigger refuses each
-- change and each delete while the tenant exists (section 8.8).
-- sms_inbound_keys holds the key of each reply that reached the resolver
-- (section 7.5). It has no tenant and no foreign key. sms_messages holds one row
-- for each logical text. The prune removes the body and the number and keeps the
-- row (section 8.2). The tables get no audit trigger (section 8.9). An existing
-- migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE sms_numbers (
    number text PRIMARY KEY CONSTRAINT sms_numbers_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sms_numbers_tenant_id_idx ON sms_numbers (tenant_id);

CREATE TABLE sms_consent (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    number text NOT NULL CONSTRAINT sms_consent_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    kind text NOT NULL CONSTRAINT sms_consent_kind_check CHECK (kind IN ('opt_in', 'stop', 'start', 'help')),
    source text NOT NULL CONSTRAINT sms_consent_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    source_ref text NOT NULL DEFAULT '' CONSTRAINT sms_consent_source_ref_check CHECK (octet_length(source_ref) <= 200),
    event_at timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_consent_opt_in_ref_check CHECK (kind <> 'opt_in' OR source_ref <> '')
);
CREATE INDEX sms_consent_number_idx ON sms_consent (tenant_id, number, id DESC);
CREATE UNIQUE INDEX sms_consent_proof_key ON sms_consent (tenant_id, number, kind, source, source_ref)
    WHERE kind = 'opt_in' OR source = 'inbound';

-- +goose StatementBegin
CREATE FUNCTION sms_consent_order() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('sms-consent:' || NEW.tenant_id || ':' || NEW.number, 0));
    NEW.id := nextval(pg_get_serial_sequence('sms_consent', 'id'));
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER sms_consent_order BEFORE INSERT ON sms_consent
    FOR EACH ROW EXECUTE FUNCTION sms_consent_order();

-- +goose StatementBegin
CREATE FUNCTION sms_consent_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND NOT EXISTS (SELECT 1 FROM tenants WHERE id = OLD.tenant_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'sms_consent is append-only' USING ERRCODE = 'restrict_violation';
END $$;
-- +goose StatementEnd
CREATE TRIGGER sms_consent_guard BEFORE UPDATE OR DELETE ON sms_consent
    FOR EACH ROW EXECUTE FUNCTION sms_consent_guard();
CREATE TRIGGER sms_consent_guard_truncate BEFORE TRUNCATE ON sms_consent
    FOR EACH STATEMENT EXECUTE FUNCTION sms_consent_guard();

CREATE TABLE sms_inbound_keys (
    source text NOT NULL CONSTRAINT sms_inbound_keys_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    event_key text NOT NULL CONSTRAINT sms_inbound_keys_event_key_check CHECK (octet_length(event_key) BETWEEN 1 AND 200),
    event_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_inbound_keys_pkey PRIMARY KEY (source, event_key)
);

CREATE TABLE sms_messages (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key text NOT NULL CONSTRAINT sms_messages_key_check CHECK (octet_length(idempotency_key) BETWEEN 1 AND 200),
    to_number text CONSTRAINT sms_messages_to_number_check CHECK (to_number ~ '^\+[1-9][0-9]{6,14}$'),
    from_number text NOT NULL CONSTRAINT sms_messages_from_number_check CHECK (from_number ~ '^\+[1-9][0-9]{6,14}$'),
    body text,
    status text NOT NULL DEFAULT 'sending' CONSTRAINT sms_messages_status_check
        CHECK (status IN ('sending', 'sent', 'failed', 'unknown')),
    error_code text NOT NULL DEFAULT '' CONSTRAINT sms_messages_error_code_check CHECK (error_code ~ '^([a-z0-9][a-z0-9_]{0,63})?$'),
    provider text NOT NULL DEFAULT '',
    provider_id text NOT NULL DEFAULT '' CONSTRAINT sms_messages_provider_id_check CHECK (octet_length(provider_id) <= 200),
    created_at timestamptz NOT NULL DEFAULT now(),
    claimed_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    pruned_at timestamptz,
    vendor_redacted_at timestamptz,
    CONSTRAINT sms_messages_tenant_key_key UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT sms_messages_sending_check CHECK (status <> 'sending' OR (body IS NOT NULL AND to_number IS NOT NULL))
);
CREATE INDEX sms_messages_limit_idx ON sms_messages (tenant_id, created_at);
CREATE INDEX sms_messages_open_idx ON sms_messages (claimed_at) WHERE status = 'sending';
CREATE INDEX sms_messages_prune_idx ON sms_messages (finished_at) WHERE pruned_at IS NULL AND status <> 'sending';

-- +goose Down
-- The old schema has no texts. Each text, each consent row, and each number is lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no texts
DROP TABLE sms_messages;
DROP TABLE sms_inbound_keys;
DROP TABLE sms_consent;
DROP TABLE sms_numbers;
DROP FUNCTION sms_consent_guard();
DROP FUNCTION sms_consent_order();
