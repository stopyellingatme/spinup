-- +goose Up
-- The move of the app tables to tenants (ADR 0043 section 15.5). spinup upgrade
-- wrote this file with the codemod 0009_tenancy. The kit migrations run first, so each
-- user has a personal tenant. Each row moves to the personal tenant of its maker
-- (user_id). DISABLE TRIGGER USER stops the audit trigger for the backfill.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

ALTER TABLE imports DISABLE TRIGGER USER;
ALTER TABLE imports ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE imports AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
-- spinup:allow-destructive the backfill above gives each row a tenant
ALTER TABLE imports ALTER COLUMN tenant_id SET NOT NULL;
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE UNIQUE INDEX imports_tenant_id_id_idx ON imports (tenant_id, id);
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE INDEX imports_user_id_idx ON imports (user_id);
ALTER TABLE imports ENABLE TRIGGER USER;

ALTER TABLE notes DISABLE TRIGGER USER;
ALTER TABLE notes ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE notes AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
-- spinup:allow-destructive the backfill above gives each row a tenant
ALTER TABLE notes ALTER COLUMN tenant_id SET NOT NULL;
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE INDEX notes_user_id_idx ON notes (user_id);
ALTER TABLE notes ENABLE TRIGGER USER;

ALTER TABLE projects DISABLE TRIGGER USER;
ALTER TABLE projects ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE projects AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
-- spinup:allow-destructive the backfill above gives each row a tenant
ALTER TABLE projects ALTER COLUMN tenant_id SET NOT NULL;
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);
-- spinup:allow-destructive the app is stopped for the tenancy move
CREATE INDEX projects_user_id_idx ON projects (user_id);
ALTER TABLE projects ENABLE TRIGGER USER;

ALTER TABLE notes DROP CONSTRAINT notes_project_id_fkey;
ALTER TABLE notes ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id);

DROP INDEX imports_user_id_id_idx;
DROP INDEX notes_user_id_id_idx;
DROP INDEX projects_user_id_id_idx;

-- +goose Down
-- The old schema holds a row only in the personal tenant of its maker. The check
-- refuses the rollback, and changes nothing, when a row is in another tenant.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM imports AS r LEFT JOIN tenants AS t ON t.personal_user_id = r.user_id WHERE t.id IS DISTINCT FROM r.tenant_id) THEN
        RAISE EXCEPTION 'cannot move imports back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM notes AS r LEFT JOIN tenants AS t ON t.personal_user_id = r.user_id WHERE t.id IS DISTINCT FROM r.tenant_id) THEN
        RAISE EXCEPTION 'cannot move notes back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
    IF EXISTS (SELECT 1 FROM projects AS r LEFT JOIN tenants AS t ON t.personal_user_id = r.user_id WHERE t.id IS DISTINCT FROM r.tenant_id) THEN
        RAISE EXCEPTION 'cannot move projects back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';
    END IF;
END
$$;
-- +goose StatementEnd
CREATE UNIQUE INDEX imports_user_id_id_idx ON imports (user_id, id);
CREATE UNIQUE INDEX notes_user_id_id_idx ON notes (user_id, id);
CREATE UNIQUE INDEX projects_user_id_id_idx ON projects (user_id, id);
ALTER TABLE notes DROP CONSTRAINT notes_project_id_fkey;
ALTER TABLE notes ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, user_id) REFERENCES projects (id, user_id);
DROP INDEX projects_user_id_idx;
ALTER TABLE projects DROP COLUMN tenant_id;
DROP INDEX notes_user_id_idx;
ALTER TABLE notes DROP COLUMN tenant_id;
DROP INDEX imports_user_id_idx;
ALTER TABLE imports DROP COLUMN tenant_id;
