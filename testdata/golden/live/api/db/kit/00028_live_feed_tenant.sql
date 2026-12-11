-- +goose Up
-- Add the nullable column and the foreign key without a table scan.
ALTER TABLE live_feeds ADD COLUMN tenant_id bigint;
ALTER TABLE live_feeds ADD CONSTRAINT live_feeds_tenant_id_fkey
    FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE NOT VALID;

-- +goose Down
ALTER TABLE live_feeds DROP COLUMN tenant_id;
