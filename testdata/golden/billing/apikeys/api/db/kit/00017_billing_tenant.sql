-- +goose Up
-- spinup:safe
-- The tenant is the billing customer (ADR 0043 section 12). Four tables move from
-- the user to the tenant. The backfill gives each row the personal tenant of its
-- user. Each customer_id stays in its row. billing_events does not change. The old
-- user_id columns stay for one release with no NOT NULL and no foreign key, and the
-- new code does not write them (section 3.5). billing_usage_reports.user_id keeps
-- the meter event identifier of a report from before the move (section 12.6). An
-- existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

-- The row triggers go first, so the backfill writes no audit event. The block at
-- the end attaches them again with the new arguments (sections 3.3 and 3.4).
-- spinup:allow-destructive drops the audit row triggers for the backfill and attaches them again below
DROP TRIGGER IF EXISTS billing_customers_audit ON billing_customers;
-- spinup:allow-destructive drops the audit row triggers for the backfill and attaches them again below
DROP TRIGGER IF EXISTS billing_subscriptions_audit ON billing_subscriptions;
-- spinup:allow-destructive drops the audit row triggers for the backfill and attaches them again below
DROP TRIGGER IF EXISTS billing_entitlements_audit ON billing_entitlements;

-- A tenant has zero or one Stripe customer.
ALTER TABLE billing_customers ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE billing_customers AS c SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = c.user_id;
-- spinup:allow-destructive the backfill above gives each customer a tenant in this transaction
ALTER TABLE billing_customers ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE billing_customers DROP CONSTRAINT billing_customers_pkey;
ALTER TABLE billing_customers ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE billing_customers DROP CONSTRAINT billing_customers_user_id_fkey;
ALTER TABLE billing_customers ADD PRIMARY KEY (tenant_id);

-- The primary key id of a subscription stays.
ALTER TABLE billing_subscriptions ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE billing_subscriptions AS s SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = s.user_id;
-- spinup:allow-destructive the backfill above gives each subscription a tenant in this transaction
ALTER TABLE billing_subscriptions ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE billing_subscriptions ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE billing_subscriptions DROP CONSTRAINT billing_subscriptions_user_id_fkey;
-- spinup:allow-destructive the index is built in the transaction of the backfill
CREATE INDEX billing_subscriptions_tenant_id_idx ON billing_subscriptions (tenant_id);

-- The effective plan of each tenant. A tenant with no row has the default plan.
ALTER TABLE billing_entitlements ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE billing_entitlements AS e SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = e.user_id;
-- spinup:allow-destructive the backfill above gives each entitlement a tenant in this transaction
ALTER TABLE billing_entitlements ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE billing_entitlements DROP CONSTRAINT billing_entitlements_pkey;
ALTER TABLE billing_entitlements ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE billing_entitlements DROP CONSTRAINT billing_entitlements_user_id_fkey;
ALTER TABLE billing_entitlements ADD PRIMARY KEY (tenant_id);

-- The API key calls of each tenant and UTC day that the usage job sent to Stripe.
-- A row with a user_id is a row from before the move. Its meter events keep the
-- identifier with that user ID, so Stripe counts a retry one time.
ALTER TABLE billing_usage_reports ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE billing_usage_reports AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
-- spinup:allow-destructive the backfill above gives each usage report a tenant in this transaction
ALTER TABLE billing_usage_reports ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE billing_usage_reports DROP CONSTRAINT billing_usage_reports_pkey;
ALTER TABLE billing_usage_reports ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE billing_usage_reports DROP CONSTRAINT billing_usage_reports_user_id_fkey;
ALTER TABLE billing_usage_reports ADD PRIMARY KEY (tenant_id, day);

-- The audit module records the customer, subscription, and entitlement changes. The
-- tenant of an event comes from the column tenant_id of the row, so no trigger passes
-- an owner column (section 3.4). The block acts only when the audit functions exist.
-- When the audit module comes later, the doctor check billing-wired prints the attach
-- statements.
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_customers') AND tgname = 'billing_customers_audit') THEN
            CREATE TRIGGER billing_customers_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_customers
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_customers') AND tgname = 'billing_customers_audit_truncate') THEN
            CREATE TRIGGER billing_customers_audit_truncate AFTER TRUNCATE ON public.billing_customers
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_subscriptions') AND tgname = 'billing_subscriptions_audit') THEN
            CREATE TRIGGER billing_subscriptions_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_subscriptions
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_subscriptions') AND tgname = 'billing_subscriptions_audit_truncate') THEN
            CREATE TRIGGER billing_subscriptions_audit_truncate AFTER TRUNCATE ON public.billing_subscriptions
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_entitlements') AND tgname = 'billing_entitlements_audit') THEN
            CREATE TRIGGER billing_entitlements_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_entitlements
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.billing_entitlements') AND tgname = 'billing_entitlements_audit_truncate') THEN
            CREATE TRIGGER billing_entitlements_audit_truncate AFTER TRUNCATE ON public.billing_entitlements
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The old schema gives each billing row to one user. The Down part refuses a
-- database that the old schema cannot hold, and then changes nothing (section 3.6).
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM billing_customers WHERE user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move billing_customers back: a row has no user_id. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_customers AS r LEFT JOIN tenants AS t ON t.id = r.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM r.user_id) THEN
        RAISE EXCEPTION 'cannot move billing_customers back: a row belongs to a tenant that is not the personal tenant of its user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_subscriptions WHERE user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move billing_subscriptions back: a row has no user_id. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_subscriptions AS r LEFT JOIN tenants AS t ON t.id = r.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM r.user_id) THEN
        RAISE EXCEPTION 'cannot move billing_subscriptions back: a row belongs to a tenant that is not the personal tenant of its user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_entitlements WHERE user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move billing_entitlements back: a row has no user_id. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_entitlements AS r LEFT JOIN tenants AS t ON t.id = r.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM r.user_id) THEN
        RAISE EXCEPTION 'cannot move billing_entitlements back: a row belongs to a tenant that is not the personal tenant of its user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_usage_reports WHERE user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move billing_usage_reports back: a row has no user_id. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM billing_usage_reports AS r LEFT JOIN tenants AS t ON t.id = r.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM r.user_id) THEN
        RAISE EXCEPTION 'cannot move billing_usage_reports back: a row belongs to a tenant that is not the personal tenant of its user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
END
$$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS billing_customers_audit ON billing_customers;
DROP TRIGGER IF EXISTS billing_subscriptions_audit ON billing_subscriptions;
DROP TRIGGER IF EXISTS billing_entitlements_audit ON billing_entitlements;

ALTER TABLE billing_usage_reports DROP CONSTRAINT billing_usage_reports_pkey;
ALTER TABLE billing_usage_reports ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE billing_usage_reports ADD CONSTRAINT billing_usage_reports_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE billing_usage_reports ADD PRIMARY KEY (user_id, day);
ALTER TABLE billing_usage_reports DROP COLUMN tenant_id;

ALTER TABLE billing_entitlements DROP CONSTRAINT billing_entitlements_pkey;
ALTER TABLE billing_entitlements ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE billing_entitlements ADD CONSTRAINT billing_entitlements_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE billing_entitlements ADD PRIMARY KEY (user_id);
ALTER TABLE billing_entitlements DROP COLUMN tenant_id;

DROP INDEX billing_subscriptions_tenant_id_idx;
ALTER TABLE billing_subscriptions ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE billing_subscriptions ADD CONSTRAINT billing_subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE billing_subscriptions DROP COLUMN tenant_id;

ALTER TABLE billing_customers DROP CONSTRAINT billing_customers_pkey;
ALTER TABLE billing_customers ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE billing_customers ADD CONSTRAINT billing_customers_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE billing_customers ADD PRIMARY KEY (user_id);
ALTER TABLE billing_customers DROP COLUMN tenant_id;
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
        CREATE TRIGGER billing_customers_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_customers
            FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'user_id');
        CREATE TRIGGER billing_subscriptions_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_subscriptions
            FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'id');
        CREATE TRIGGER billing_entitlements_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_entitlements
            FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'user_id');
    END IF;
END
$$;
-- +goose StatementEnd
