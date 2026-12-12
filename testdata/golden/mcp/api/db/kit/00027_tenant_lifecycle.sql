-- +goose Up
-- spinup:safe
CREATE TABLE tenant_exports (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    requested_by text NOT NULL,
    state text NOT NULL DEFAULT 'queued' CONSTRAINT tenant_exports_state_check CHECK (state IN ('queued', 'running', 'ready', 'failed')),
    error text CONSTRAINT tenant_exports_error_check CHECK (error IS NULL OR error IN ('too_large', 'failed')),
    size bigint,
    sha256 text,
    created_at timestamptz NOT NULL DEFAULT now(),
    ready_at timestamptz,
    CONSTRAINT tenant_exports_tenant_id_id_key UNIQUE (tenant_id, id)
);
CREATE UNIQUE INDEX tenant_exports_open_idx ON tenant_exports (tenant_id) WHERE state IN ('queued', 'running');
CREATE TABLE tenant_export_parts (
    export_id bigint NOT NULL REFERENCES tenant_exports(id) ON DELETE CASCADE,
    seq integer NOT NULL,
    data bytea NOT NULL CONSTRAINT tenant_export_parts_size_check CHECK (octet_length(data) BETWEEN 1 AND 1048576),
    PRIMARY KEY (export_id, seq)
);
CREATE TABLE tenant_removal_skips (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    hook text NOT NULL,
    reason text NOT NULL,
    skipped_by text NOT NULL,
    skipped_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, hook)
);
CREATE TABLE tenant_removals (
    tenant_id bigint PRIMARY KEY,
    removed_at timestamptz NOT NULL,
    job_id bigint
);

-- +goose Down
DROP TABLE tenant_removals;
DROP TABLE tenant_removal_skips;
DROP TABLE tenant_export_parts;
DROP TABLE tenant_exports;
