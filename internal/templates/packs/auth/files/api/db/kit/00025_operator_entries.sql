-- +goose Up
-- spinup:safe
CREATE TABLE operator_entries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    operator_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    home_tenant_id bigint,
    reason text NOT NULL CONSTRAINT operator_entries_reason_check CHECK (char_length(btrim(reason)) BETWEEN 10 AND 500),
    started_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    write_reason text CONSTRAINT operator_entries_write_reason_check CHECK (write_reason IS NULL OR char_length(btrim(write_reason)) BETWEEN 10 AND 500),
    write_until timestamptz,
    ended_at timestamptz,
    end_cause text CONSTRAINT operator_entries_end_cause_check CHECK (end_cause IS NULL OR end_cause IN ('exit', 'sign_out', 'operator_cleared', 'tenant_removed')),
    CONSTRAINT operator_entries_expires_check CHECK (expires_at > started_at AND expires_at <= started_at + interval '60 minutes'),
    CONSTRAINT operator_entries_write_check CHECK (write_until IS NULL OR (write_reason IS NOT NULL AND write_until <= expires_at)),
    CONSTRAINT operator_entries_tenant_id_id_key UNIQUE (tenant_id, id)
);
CREATE INDEX operator_entries_operator_idx ON operator_entries (operator_id) WHERE ended_at IS NULL;
ALTER TABLE sessions ADD COLUMN entry_id bigint REFERENCES operator_entries(id) ON DELETE SET NULL;
ALTER TABLE tenants
    ADD COLUMN state text NOT NULL DEFAULT 'active'
        CONSTRAINT tenants_state_check CHECK (state IN ('active', 'marked', 'removing')),
    ADD COLUMN delete_requested_at timestamptz,
    ADD COLUMN delete_after timestamptz,
    ADD COLUMN delete_requested_by text,
    ADD COLUMN delete_reason text,
    ADD COLUMN removing_at timestamptz,
    ADD CONSTRAINT tenants_delete_check CHECK ((state = 'active') = (delete_after IS NULL)),
    ADD CONSTRAINT tenants_removing_check CHECK ((state = 'removing') = (removing_at IS NOT NULL));
CREATE INDEX tenants_delete_after_idx ON tenants (delete_after) WHERE state <> 'active';

-- +goose Down
ALTER TABLE sessions DROP COLUMN entry_id;
DROP TABLE operator_entries;
ALTER TABLE tenants
    DROP COLUMN state,
    DROP COLUMN delete_requested_at,
    DROP COLUMN delete_after,
    DROP COLUMN delete_requested_by,
    DROP COLUMN delete_reason,
    DROP COLUMN removing_at;
