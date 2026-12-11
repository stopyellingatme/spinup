-- +goose Up
-- spinup:safe
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE mail_submissions (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    key text NOT NULL,
    message_sha256 bytea NOT NULL,
    job_id bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz,
    PRIMARY KEY (tenant_id, key),
    CHECK (key ~ '^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$'),
    CHECK (octet_length(message_sha256) = 32)
);

-- +goose Down
-- spinup:allow-destructive the previous schema has no mail ledger
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

DROP TABLE mail_submissions;
