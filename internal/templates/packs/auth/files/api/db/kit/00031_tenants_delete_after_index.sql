-- +goose NO TRANSACTION
-- +goose Up
-- Migration 00025 commits before this scan. The scan permits reads and writes.
CREATE INDEX CONCURRENTLY IF NOT EXISTS tenants_delete_after_idx ON tenants (delete_after) WHERE state <> 'active';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS tenants_delete_after_idx;
