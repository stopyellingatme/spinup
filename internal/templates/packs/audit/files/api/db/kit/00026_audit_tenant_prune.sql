-- +goose Up
-- spinup:safe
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

    IF current_setting('spinup.audit_values', true) = 'off' THEN
        diff := '{}'::jsonb;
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

-- +goose StatementBegin
CREATE FUNCTION audit_prune_tenant(tenant bigint, reason text) RETURNS bigint
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
    removed bigint;
    actor jsonb;
BEGIN
    IF audit_prune_tenant.tenant IS NULL OR audit_prune_tenant.tenant <= 0 THEN
        RAISE EXCEPTION 'audit: a tenant ID is required'
            USING HINT = 'Try: pass a positive tenant ID.';
    END IF;
    IF coalesce(btrim(audit_prune_tenant.reason), '') = '' THEN
        RAISE EXCEPTION 'audit: a prune needs a reason'
            USING HINT = 'Try: pass a reason for the removal.';
    END IF;
    IF EXISTS (SELECT 1 FROM public.tenants WHERE id = audit_prune_tenant.tenant) THEN
        RAISE EXCEPTION 'audit: cannot prune a tenant that exists'
            USING HINT = 'Try: remove the tenant first.';
    END IF;
    PERFORM set_config('spinup.audit_prune', 'on', true);
    DELETE FROM public.audit_events WHERE tenant_id = audit_prune_tenant.tenant;
    GET DIAGNOSTICS removed = ROW_COUNT;
    PERFORM set_config('spinup.audit_prune', 'off', true);
    actor := audit_actor();
    PERFORM audit_append(
        'audit.prune_tenant', 'audit_events', audit_prune_tenant.tenant::text, NULL,
        jsonb_build_object('count', removed),
        actor ->> 'kind', (actor ->> 'id')::bigint, actor ->> 'email', actor ->> 'role',
        actor ->> 'source', audit_prune_tenant.reason, actor ->> 'request_id');
    RETURN removed;
END
$$;
-- +goose StatementEnd

-- +goose Down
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
DROP FUNCTION audit_prune_tenant(bigint, text);
