-- +goose Up
-- spinup:safe
-- API keys belong to a tenant (ADR 0043 section 9). A key gets the tenant and the
-- role of its maker. Plans and quotas move from the user to the tenant.
-- api_keys.user_id stays: it is the maker of the key. api_key_plans.user_id stays
-- for one release with no NOT NULL and no foreign key, and the new code does not
-- write it (section 3.5). api_key_usage does not change. An existing migration
-- never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

-- The row triggers go first, so the backfill writes no audit event. The block at
-- the end attaches them again (section 3.3).
-- spinup:allow-destructive drops the audit row triggers for the backfill and attaches them again below
DROP TRIGGER IF EXISTS api_keys_audit ON api_keys;
-- spinup:allow-destructive drops the audit row triggers for the backfill and attaches them again below
DROP TRIGGER IF EXISTS api_key_plans_audit ON api_key_plans;

-- A key that exists keeps the role of its user, so the move gives it no more rights.
ALTER TABLE api_keys
    ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE,
    ADD COLUMN role text NOT NULL DEFAULT '';
UPDATE api_keys AS k SET tenant_id = t.id, role = u.role
    FROM users AS u JOIN tenants AS t ON t.personal_user_id = u.id WHERE u.id = k.user_id;
-- spinup:allow-destructive the backfill above gives each key a tenant in this transaction
ALTER TABLE api_keys ALTER COLUMN tenant_id SET NOT NULL;
-- spinup:allow-destructive the index is built in the transaction of the backfill
CREATE INDEX api_keys_tenant_id_idx ON api_keys (tenant_id, id);

ALTER TABLE api_key_plans ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE api_key_plans AS p SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = p.user_id;
ALTER TABLE api_key_plans DROP CONSTRAINT api_key_plans_pkey;
ALTER TABLE api_key_plans ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE api_key_plans DROP CONSTRAINT api_key_plans_user_id_fkey;
ALTER TABLE api_key_plans ADD PRIMARY KEY (tenant_id);

-- The audit module records key and plan changes. The tenant of an event comes from
-- the column tenant_id of the row, so no trigger passes it (section 3.4). The block
-- acts only when the audit functions exist. When the audit module comes later, the
-- doctor check apikeys-wired prints the attach statements.
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.api_keys') AND tgname = 'api_keys_audit') THEN
            CREATE TRIGGER api_keys_audit AFTER INSERT OR UPDATE OR DELETE ON public.api_keys
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'id', 'token_hash');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.api_keys') AND tgname = 'api_keys_audit_truncate') THEN
            CREATE TRIGGER api_keys_audit_truncate AFTER TRUNCATE ON public.api_keys
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.api_key_plans') AND tgname = 'api_key_plans_audit') THEN
            CREATE TRIGGER api_key_plans_audit AFTER INSERT OR UPDATE OR DELETE ON public.api_key_plans
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.api_key_plans') AND tgname = 'api_key_plans_audit_truncate') THEN
            CREATE TRIGGER api_key_plans_audit_truncate AFTER TRUNCATE ON public.api_key_plans
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The old schema gives each key and each plan to one user. The Down part refuses
-- a database that the old schema cannot hold, and then changes nothing (section 3.6).
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM api_key_plans WHERE user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move API key plans back: a plan row has no user_id. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM api_key_plans AS p LEFT JOIN tenants AS t ON t.id = p.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM p.user_id) THEN
        RAISE EXCEPTION 'cannot move API key plans back: a plan row belongs to a tenant that is not the personal tenant of its user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM api_keys AS k LEFT JOIN tenants AS t ON t.id = k.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM k.user_id) THEN
        RAISE EXCEPTION 'cannot move API keys back: a key belongs to a tenant that is not the personal tenant of its maker. Try: revoke and prune the key, or restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: revoke and prune the key, or restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
END
$$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS api_key_plans_audit ON api_key_plans;
ALTER TABLE api_key_plans DROP CONSTRAINT api_key_plans_pkey;
ALTER TABLE api_key_plans ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE api_key_plans ADD CONSTRAINT api_key_plans_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE api_key_plans ADD PRIMARY KEY (user_id);
ALTER TABLE api_key_plans DROP COLUMN tenant_id;
DROP INDEX api_keys_tenant_id_idx;
ALTER TABLE api_keys DROP COLUMN role, DROP COLUMN tenant_id;
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
        CREATE TRIGGER api_key_plans_audit AFTER INSERT OR UPDATE OR DELETE ON public.api_key_plans
            FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'user_id');
    END IF;
END
$$;
-- +goose StatementEnd
