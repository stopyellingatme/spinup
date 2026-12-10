-- +goose Up
-- spinup:safe
-- The tenant of an audit event (ADR 0043 section 6). An event keeps the tenant
-- of its row in audit_events.tenant_id. The column has no foreign key: an event
-- outlives its tenant, as it outlives its record. owner_id keeps its meaning: the
-- user that owns or made the row. An event with no tenant (a shared table, a flag,
-- or an event from before the move with no owner) is visible only to an operator.
-- An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

ALTER TABLE audit_events ADD COLUMN tenant_id bigint;
-- spinup:allow-destructive the index is built in the transaction of the backfill
CREATE INDEX audit_events_tenant_idx ON audit_events (tenant_id, table_name, record_id, id DESC);

-- The second form of audit_append takes the tenant as its 13th argument. The
-- form with 12 arguments stays and writes no tenant.
-- +goose StatementBegin
CREATE FUNCTION audit_append(
    action text, table_name text, record_id text, owner_id bigint, changes jsonb,
    actor_kind text, actor_id bigint, actor_email text, actor_role text,
    source text, reason text, request_id text, tenant_id bigint
) RETURNS bigint
LANGUAGE sql
SECURITY INVOKER
SET search_path = pg_catalog, public, pg_temp
AS $$
    INSERT INTO public.audit_events
        (action, table_name, record_id, owner_id, changes, actor_kind, actor_id, actor_email, actor_role, source, reason, request_id, tenant_id)
    VALUES
        ($1, $2, $3, $4, coalesce($5, '{}'::jsonb), coalesce(nullif($6, ''), 'unattributed'), $7, nullif($8, ''), nullif($9, ''),
         coalesce(nullif($10, ''), 'sql'), nullif($11, ''), nullif($12, ''), $13)
    RETURNING id;
$$;
-- +goose StatementEnd

-- audit_row_change keeps its arguments and its body, with one new step: the
-- column tenant_id of the row gives the tenant of the event. No trigger argument
-- names the column, so no trigger that exists changes.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_row_change() RETURNS trigger
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
    owner_col text := '';
    key_cols text[] := ARRAY['id'];
    redacted text[] := ARRAY[]::text[];
    skipped constant text[] := ARRAY['id', 'created_at', 'updated_at'];
    old_row jsonb;
    new_row jsonb;
    cur_row jsonb;
    diff jsonb;
    key_parts text[] := ARRAY[]::text[];
    col text;
    owner_value bigint;
    tenant_value bigint;
    actor jsonb;
BEGIN
    IF TG_NARGS >= 1 THEN
        owner_col := TG_ARGV[0];
    END IF;
    IF TG_NARGS >= 2 AND TG_ARGV[1] <> '' THEN
        key_cols := string_to_array(TG_ARGV[1], ',');
    END IF;
    IF TG_NARGS >= 3 THEN
        redacted := TG_ARGV[2:TG_NARGS - 1];
    END IF;

    IF TG_OP <> 'INSERT' THEN
        old_row := to_jsonb(OLD);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        new_row := to_jsonb(NEW);
    END IF;
    cur_row := coalesce(new_row, old_row);

    IF TG_OP = 'INSERT' THEN
        SELECT coalesce(jsonb_object_agg(n.key, CASE WHEN n.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('new', audit_capped(n.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(new_row) AS n
            WHERE NOT n.key = ANY (skipped) AND jsonb_typeof(n.value) <> 'null';
    ELSIF TG_OP = 'UPDATE' THEN
        SELECT coalesce(jsonb_object_agg(n.key, CASE WHEN n.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('old', audit_capped(old_row -> n.key), 'new', audit_capped(n.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(new_row) AS n
            WHERE NOT n.key = ANY (skipped) AND n.value IS DISTINCT FROM old_row -> n.key;
        IF diff = '{}'::jsonb THEN
            RETURN NULL;
        END IF;
    ELSE
        SELECT coalesce(jsonb_object_agg(o.key, CASE WHEN o.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('old', audit_capped(o.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(old_row) AS o
            WHERE NOT o.key = ANY (skipped);
    END IF;

    FOREACH col IN ARRAY key_cols LOOP
        col := btrim(col);
        IF NOT cur_row ? col THEN
            RAISE EXCEPTION 'audit: the key column % is not a column of %', col, TG_TABLE_NAME
                USING HINT = 'Try: attach the trigger again with the key columns of the table.';
        END IF;
        key_parts := key_parts || coalesce(cur_row ->> col, '');
    END LOOP;

    IF owner_col <> '' THEN
        IF NOT cur_row ? owner_col THEN
            RAISE EXCEPTION 'audit: the owner column % is not a column of %', owner_col, TG_TABLE_NAME
                USING HINT = 'Try: attach the trigger again with the owner column of the table, or with an empty string.';
        END IF;
        owner_value := (cur_row ->> owner_col)::bigint;
    END IF;

    -- The one new step of kit migration 00013: a row with a number in the
    -- column tenant_id gives the tenant of the event.
    IF jsonb_typeof(cur_row -> 'tenant_id') = 'number' THEN
        tenant_value := (cur_row ->> 'tenant_id')::bigint;
    END IF;

    actor := audit_actor();
    PERFORM audit_append(
        CASE TG_OP WHEN 'INSERT' THEN 'create' ELSE lower(TG_OP) END, TG_TABLE_NAME, array_to_string(key_parts, ':'), owner_value, diff,
        actor ->> 'kind', (actor ->> 'id')::bigint, actor ->> 'email', actor ->> 'role',
        actor ->> 'source', actor ->> 'reason', actor ->> 'request_id', tenant_value);
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- The backfill of old events. Before the move, each row with an owner belonged
-- to one user, and the data of that user moves into the personal tenant. The guard
-- audit_events_immutable refuses the UPDATE, so the block turns the guard off and
-- on again in the transaction of this migration. A failed migration rolls both
-- back. When the host refuses DISABLE TRIGGER to the owner of the table, the block
-- raises a notice and skips the backfill: old events then have no tenant. The
-- upgrade guide (docs/upgrade/tenancy.md) gives the three statements for a role
-- that can run them. A database with no table tenants has no old event to move.
-- spinup:audit-backfill begin
-- +goose StatementBegin
-- spinup:allow-destructive the backfill turns the guard off for one UPDATE in this transaction
DO $$
BEGIN
    IF to_regclass('public.tenants') IS NULL THEN
        RETURN;
    END IF;
    BEGIN
        ALTER TABLE public.audit_events DISABLE TRIGGER audit_events_immutable;
        UPDATE public.audit_events AS e SET tenant_id = t.id FROM public.tenants AS t
            WHERE e.tenant_id IS NULL AND e.owner_id IS NOT NULL AND t.personal_user_id = e.owner_id;
        ALTER TABLE public.audit_events ENABLE TRIGGER audit_events_immutable;
    EXCEPTION WHEN insufficient_privilege THEN
        RAISE NOTICE 'audit: the tenant backfill of old events was skipped: %', SQLERRM
            USING HINT = 'Try: run the backfill of docs/upgrade/tenancy.md with the role that owns audit_events.';
    END;
END
$$;
-- +goose StatementEnd
-- spinup:audit-backfill end

-- The module audits memberships (kit migration 00012) and invitations (kit
-- migration 00018). Both migrations attach the triggers when the audit module
-- came first. This block attaches them when the audit module comes later. A
-- missing table or a trigger that exists is skipped without an error.
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regclass('public.memberships') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.memberships') AND tgname = 'memberships_audit') THEN
            CREATE TRIGGER memberships_audit AFTER INSERT OR UPDATE OR DELETE ON public.memberships
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'tenant_id,user_id');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.memberships') AND tgname = 'memberships_audit_truncate') THEN
            CREATE TRIGGER memberships_audit_truncate AFTER TRUNCATE ON public.memberships
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
    END IF;
    IF to_regclass('public.invitations') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.invitations') AND tgname = 'invitations_audit') THEN
            CREATE TRIGGER invitations_audit AFTER INSERT OR UPDATE OR DELETE ON public.invitations
                FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id', 'token_hash');
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_trigger
                WHERE tgrelid = to_regclass('public.invitations') AND tgname = 'invitations_audit_truncate') THEN
            CREATE TRIGGER invitations_audit_truncate AFTER TRUNCATE ON public.invitations
                FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
        END IF;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The Down part restores the schema of kit migration 00006. It keeps the
-- triggers of memberships and invitations: their functions stay, and the
-- migrations of those tables drop them with the tables.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_row_change() RETURNS trigger
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
    owner_col text := '';
    key_cols text[] := ARRAY['id'];
    redacted text[] := ARRAY[]::text[];
    skipped constant text[] := ARRAY['id', 'created_at', 'updated_at'];
    old_row jsonb;
    new_row jsonb;
    cur_row jsonb;
    diff jsonb;
    key_parts text[] := ARRAY[]::text[];
    col text;
    owner_value bigint;
    actor jsonb;
BEGIN
    IF TG_NARGS >= 1 THEN
        owner_col := TG_ARGV[0];
    END IF;
    IF TG_NARGS >= 2 AND TG_ARGV[1] <> '' THEN
        key_cols := string_to_array(TG_ARGV[1], ',');
    END IF;
    IF TG_NARGS >= 3 THEN
        redacted := TG_ARGV[2:TG_NARGS - 1];
    END IF;

    IF TG_OP <> 'INSERT' THEN
        old_row := to_jsonb(OLD);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        new_row := to_jsonb(NEW);
    END IF;
    cur_row := coalesce(new_row, old_row);

    IF TG_OP = 'INSERT' THEN
        SELECT coalesce(jsonb_object_agg(n.key, CASE WHEN n.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('new', audit_capped(n.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(new_row) AS n
            WHERE NOT n.key = ANY (skipped) AND jsonb_typeof(n.value) <> 'null';
    ELSIF TG_OP = 'UPDATE' THEN
        SELECT coalesce(jsonb_object_agg(n.key, CASE WHEN n.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('old', audit_capped(old_row -> n.key), 'new', audit_capped(n.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(new_row) AS n
            WHERE NOT n.key = ANY (skipped) AND n.value IS DISTINCT FROM old_row -> n.key;
        IF diff = '{}'::jsonb THEN
            RETURN NULL;
        END IF;
    ELSE
        SELECT coalesce(jsonb_object_agg(o.key, CASE WHEN o.key = ANY (redacted)
                THEN jsonb_build_object('redacted', true)
                ELSE jsonb_build_object('old', audit_capped(o.value)) END), '{}'::jsonb)
            INTO diff
            FROM jsonb_each(old_row) AS o
            WHERE NOT o.key = ANY (skipped);
    END IF;

    FOREACH col IN ARRAY key_cols LOOP
        col := btrim(col);
        IF NOT cur_row ? col THEN
            RAISE EXCEPTION 'audit: the key column % is not a column of %', col, TG_TABLE_NAME
                USING HINT = 'Try: attach the trigger again with the key columns of the table.';
        END IF;
        key_parts := key_parts || coalesce(cur_row ->> col, '');
    END LOOP;

    IF owner_col <> '' THEN
        IF NOT cur_row ? owner_col THEN
            RAISE EXCEPTION 'audit: the owner column % is not a column of %', owner_col, TG_TABLE_NAME
                USING HINT = 'Try: attach the trigger again with the owner column of the table, or with an empty string.';
        END IF;
        owner_value := (cur_row ->> owner_col)::bigint;
    END IF;

    actor := audit_actor();
    PERFORM audit_append(
        CASE TG_OP WHEN 'INSERT' THEN 'create' ELSE lower(TG_OP) END, TG_TABLE_NAME, array_to_string(key_parts, ':'), owner_value, diff,
        actor ->> 'kind', (actor ->> 'id')::bigint, actor ->> 'email', actor ->> 'role',
        actor ->> 'source', actor ->> 'reason', actor ->> 'request_id');
    RETURN NULL;
END
$$;
-- +goose StatementEnd
DROP FUNCTION audit_append(text, text, text, bigint, jsonb, text, bigint, text, text, text, text, text, bigint);
DROP INDEX audit_events_tenant_idx;
ALTER TABLE audit_events DROP COLUMN tenant_id;
