-- +goose Up
CREATE TABLE announcements (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    title text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER announcements_audit AFTER INSERT OR UPDATE OR DELETE ON announcements FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id');
CREATE TRIGGER announcements_audit_truncate AFTER TRUNCATE ON announcements FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();

-- +goose Down
DROP TRIGGER IF EXISTS announcements_audit_truncate ON announcements;
DROP TRIGGER IF EXISTS announcements_audit ON announcements;
DROP TABLE announcements;
