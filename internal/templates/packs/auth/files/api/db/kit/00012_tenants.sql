-- +goose Up
-- spinup:safe
-- Tenants and memberships for kit auth (ADR 0043 section 2). A tenant owns the data
-- of its members. A user can be a member of many tenants, and the membership holds
-- the role. A session has one active tenant. An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

-- The name of a personal tenant is the email of its user. Kit auth accepts an
-- email of at most 254 bytes, so the name limit is 254 characters.
CREATE TABLE tenants (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL CONSTRAINT tenants_name_check CHECK (char_length(name) BETWEEN 1 AND 254),
    personal_user_id bigint CONSTRAINT tenants_personal_user_id_key UNIQUE REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- An empty role is the role before this migration. Kit auth reads it as the
-- admin role in the personal tenant of the user, and as the default role in
-- each other tenant. The action "user backfill" writes the names.
CREATE TABLE memberships (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id)
);
CREATE INDEX memberships_user_id_idx ON memberships (user_id, created_at, tenant_id);

-- Only the action "user set-operator" of the app binary writes true.
ALTER TABLE users ADD COLUMN operator boolean NOT NULL DEFAULT false;

-- The active tenant of a session. The session lookup joins memberships on it.
ALTER TABLE sessions ADD COLUMN tenant_id bigint;

-- Each user gets a personal tenant and an empty membership role in it. Each open
-- session with a user moves into the personal tenant of that user. A session with
-- no user_id (from before kit migration 00007) ends at its next request.
INSERT INTO tenants (name, personal_user_id) SELECT left(email, 254), id FROM users ORDER BY id;
INSERT INTO memberships (tenant_id, user_id, role)
    SELECT t.id, t.personal_user_id, '' FROM tenants AS t ORDER BY t.id;
UPDATE sessions AS s SET tenant_id = t.id FROM tenants AS t
    WHERE s.user_id IS NOT NULL AND t.personal_user_id = s.user_id;

-- The audit module (ADR 0025) audits memberships. The block runs after the
-- backfill, so the backfill writes no audit event. Without the audit module,
-- audit_row_change does not exist and the block does nothing. When the audit
-- module comes later, its kit migration attaches the triggers.
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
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
END
$$;
-- +goose StatementEnd

-- +goose Down
-- The old schema has one role for each user and no tenant. The Down part refuses
-- a database that the old schema cannot hold, and then changes nothing.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM tenants WHERE personal_user_id IS NULL) THEN
        RAISE EXCEPTION 'cannot move tenants back: a tenant is not the personal tenant of a user. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
            WHERE t.personal_user_id IS DISTINCT FROM m.user_id) THEN
        RAISE EXCEPTION 'cannot move memberships back: a user is a member of a tenant that is not the own personal tenant. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).'
            USING HINT = 'Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
END
$$;
-- +goose StatementEnd
UPDATE users AS u SET role = m.role, updated_at = now()
    FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id AND t.personal_user_id = m.user_id
    WHERE m.user_id = u.id AND m.role <> '' AND u.role IS DISTINCT FROM m.role;
DROP TABLE memberships;
DROP TABLE tenants;
ALTER TABLE sessions DROP COLUMN tenant_id;
ALTER TABLE users DROP COLUMN operator;
