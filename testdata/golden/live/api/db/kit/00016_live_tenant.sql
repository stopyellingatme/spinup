-- +goose Up
-- A scoped feed belongs to a tenant, not to a user (ADR 0043 section 11). The
-- key "notes:5" was the feed of user 5. Now it is the feed of tenant 5. This
-- migration removes each scoped feed, and the cascade removes its patches in
-- live_outbox, so no client replays the rows of a user as the rows of a tenant.
-- A feed that is created again gets a larger epoch, so each old cursor gets a
-- sync and a new snapshot (ADR 0033). An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

-- spinup:allow-destructive the patches of a user feed must not reach the members of a tenant
DELETE FROM live_feeds WHERE key ~ ':[0-9]+$';

-- +goose Down
-- This part does nothing. The deleted feeds and patches cannot come back, and a
-- feed starts again by itself at the next Publish.
