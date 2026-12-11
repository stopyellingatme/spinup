-- +goose NO TRANSACTION
-- +goose Up
-- Migration 00028 commits before either scan. These scans permit reads and writes.
CREATE INDEX CONCURRENTLY IF NOT EXISTS live_feeds_tenant_idx ON live_feeds (tenant_id) WHERE tenant_id IS NOT NULL;
ALTER TABLE live_feeds VALIDATE CONSTRAINT live_feeds_tenant_id_fkey;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS live_feeds_tenant_idx;
