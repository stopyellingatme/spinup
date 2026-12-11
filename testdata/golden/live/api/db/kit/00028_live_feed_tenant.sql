-- +goose Up
ALTER TABLE live_feeds ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
CREATE INDEX live_feeds_tenant_idx ON live_feeds (tenant_id) WHERE tenant_id IS NOT NULL;

-- +goose Down
ALTER TABLE live_feeds DROP COLUMN tenant_id;
