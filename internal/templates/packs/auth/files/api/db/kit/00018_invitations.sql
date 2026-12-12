-- +goose Up
-- spinup:safe
-- Invitations into a tenant (ADR 0043 section 13.5). An admin of a tenant invites
-- an email with a role. The mail holds a token of 32 random bytes, and the table
-- stores only its SHA-256 hash. The email is trimmed and in lower case, as
-- users.email is. An existing migration never changes.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);

CREATE TABLE invitations (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    email text NOT NULL,
    role text NOT NULL,
    token_hash bytea NOT NULL CONSTRAINT invitations_token_hash_key UNIQUE,
    invited_by bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz
);
-- One open invitation for each email in a tenant. A new invitation replaces it.
CREATE UNIQUE INDEX invitations_open_idx ON invitations (tenant_id, email) WHERE accepted_at IS NULL;

-- The audit module (ADR 0025) audits invitations and hides the token hash.
-- Without the audit module, audit_row_change does not exist and the block does
-- nothing. When the audit module comes later, its kit migration 00013 attaches
-- the triggers (ADR 0043 section 3.4).
-- +goose StatementBegin
-- spinup:allow-destructive adds audit triggers only when absent
DO $$
BEGIN
    IF to_regprocedure('public.audit_row_change()') IS NOT NULL THEN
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
-- The old schema has no invitations. Each open invitation is lost.
SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);
-- spinup:allow-destructive the old schema has no invitations
DROP TABLE invitations;
