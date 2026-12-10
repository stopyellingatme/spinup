-- +goose Up
-- spinup:safe
-- A flag gets an override for each tenant and a rule for operators (ADR 0043
-- section 10). feature_flag_users does not change. An existing migration never
-- changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

ALTER TABLE feature_flags ADD COLUMN operators boolean NOT NULL DEFAULT false;
CREATE TABLE feature_flag_tenants (
    flag_key text NOT NULL REFERENCES feature_flags(key) ON DELETE CASCADE,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    enabled boolean NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (flag_key, tenant_id)
);

-- The audit module records the tenant overrides. The tenant of an event comes from
-- the column tenant_id of the row, so the trigger passes no owner column (section 3.4).
-- The block acts only when the audit functions exist. When the audit module comes
-- later, the doctor check flags-wired prints the attach statements.
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.feature_flag_tenants') AND tgname = 'feature_flag_tenants_audit') THEN
            CREATE TRIGGER feature_flag_tenants_audit AFTER INSERT OR UPDATE OR DELETE ON public.feature_flag_tenants
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'flag_key,tenant_id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.feature_flag_tenants') AND tgname = 'feature_flag_tenants_audit_truncate') THEN
            CREATE TRIGGER feature_flag_tenants_audit_truncate AFTER TRUNCATE ON public.feature_flag_tenants
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The old schema has no tenant override and no operator rule. The Down part drops
-- both, so each tenant override and each operator rule is lost (section 3.6).
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no tenant overrides
DROP TABLE feature_flag_tenants;
-- spinup:allow-destructive the old schema has no operator rule
ALTER TABLE feature_flags DROP COLUMN operators;
