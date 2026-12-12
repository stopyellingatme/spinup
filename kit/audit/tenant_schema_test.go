package audit_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
)

// The tests of kit migration 00013_audit_tenant.sql (ADR 0043 section 6). They
// run the kit migrations of auth (with 00012_tenants.sql) and the audit
// migrations through goose in one space, as the schema tests above do.

const tenantFile = "00013_audit_tenant.sql"

// tenantShape returns init, every kit migration of auth before 00018, and audit
// 00006. With withTenant, it also holds 00013. The tests of the invitations
// table create the table themselves.
func tenantShape(t *testing.T, withTenant bool) fstest.MapFS {
	t.Helper()
	fsys := packsql.Kit(t, "auth")
	delete(fsys, "00018_invitations.sql")
	fsys["00001_init.sql"] = packFile(t, "api", "00001_init.sql")
	fsys["00006_audit_events.sql"] = packFile(t, "audit", "00006_audit_events.sql")
	if withTenant {
		fsys[tenantFile] = packFile(t, "audit", tenantFile)
	}
	return fsys
}

// invitationsSQL is the table of ADR 0043 section 13.5. Kit migration 00018
// does not exist yet, so the tests create the table themselves.
const invitationsSQL = `CREATE TABLE invitations (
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
CREATE UNIQUE INDEX invitations_open_idx ON invitations (tenant_id, email) WHERE accepted_at IS NULL`

func queryInt64(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// tenantOf returns the tenant_id of the event id, or nil.
func tenantOf(t *testing.T, pool *pgxpool.Pool, id int64) *int64 {
	t.Helper()
	var tenant *int64
	if err := pool.QueryRow(context.Background(), `SELECT tenant_id FROM audit_events WHERE id = $1`, id).Scan(&tenant); err != nil {
		t.Fatalf("event %d: %v", id, err)
	}
	return tenant
}

func wantTenant(t *testing.T, pool *pgxpool.Pool, id int64, want int64) {
	t.Helper()
	got := tenantOf(t, pool, id)
	switch {
	case want == 0 && got != nil:
		t.Errorf("event %d has the tenant %d, want none", id, *got)
	case want != 0 && (got == nil || *got != want):
		t.Errorf("event %d has the tenant %v, want %d", id, got, want)
	}
}

// auditSchema returns the audit objects of the database as sorted lines: the
// columns and indexes of audit_events, the audit functions, and every trigger.
func auditSchema(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	err := pool.QueryRow(context.Background(), `SELECT string_agg(x, E'\n' ORDER BY x) FROM (
		SELECT 'column ' || attname || ' ' || format_type(atttypid, atttypmod) || ' ' || attnotnull
			FROM pg_attribute WHERE attrelid = 'public.audit_events'::regclass AND attnum > 0 AND NOT attisdropped
		UNION ALL SELECT 'index ' || indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'audit_events'
		UNION ALL SELECT 'function ' || pg_get_functiondef(p.oid) FROM pg_proc AS p
			WHERE p.pronamespace = 'public'::regnamespace AND p.proname LIKE 'audit\_%'
		UNION ALL SELECT 'trigger ' || pg_get_triggerdef(oid) || ' ' || tgenabled::text FROM pg_trigger WHERE NOT tgisinternal
	) AS s(x)`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// triggerDefs returns the definition of each trigger that is not internal, by name.
func triggerDefs(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT tgrelid::regclass::text || '.' || tgname, pg_get_triggerdef(oid)
		FROM pg_trigger WHERE NOT tgisinternal`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatal(err)
		}
		out[name] = def
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTenantMigration covers the column, the index, the backfill, the guard,
// and the Down part of 00013.
func TestTenantMigration(t *testing.T) {
	t.Parallel()
	pool, url := schemaDB(t)
	fsys := tenantShape(t, false)
	migrate(t, url, fsys, -1)
	ana := queryInt64(t, pool, `INSERT INTO users (email, password_hash) VALUES ('ana@example.com', 'h') RETURNING id`)
	personal := queryInt64(t, pool, `INSERT INTO tenants (name, personal_user_id) VALUES ('ana@example.com', $1) RETURNING id`, ana)
	queryInt64(t, pool, `INSERT INTO tenants (name) VALUES ('a team') RETURNING id`)
	owned := queryInt64(t, pool, `SELECT audit_append('export', 'notes', '1', $1, NULL, 'user', $1, 'ana@example.com', '', 'api', '', '')`, ana)
	shared := queryInt64(t, pool, `SELECT audit_append('export', 'flags', '*', NULL, NULL, 'system', NULL, '', '', 'job', '', '')`)
	before := auditSchema(t, pool)

	fsys[tenantFile] = packFile(t, "audit", tenantFile)
	migrate(t, url, fsys, -1)

	if n := queryInt64(t, pool, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'audit_events' AND column_name = 'tenant_id' AND data_type = 'bigint' AND is_nullable = 'YES'`); n != 1 {
		t.Errorf("audit_events.tenant_id bigint (nullable) columns = %d, want 1", n)
	}
	if n := queryInt64(t, pool, `SELECT count(*) FROM pg_indexes WHERE tablename = 'audit_events' AND indexname = 'audit_events_tenant_idx'
		AND indexdef LIKE '%(tenant_id, table_name, record_id, id DESC)'`); n != 1 {
		t.Errorf("the index audit_events_tenant_idx is missing or has other columns")
	}
	if n := queryInt64(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'audit_events'::regclass AND contype = 'f'`); n != 0 {
		t.Errorf("audit_events has %d foreign keys, want none: an event outlives its tenant", n)
	}
	wantTenant(t, pool, owned, personal)
	wantTenant(t, pool, shared, 0)
	if n := queryInt64(t, pool, `SELECT count(*) FROM audit_events WHERE owner_id IS NULL AND tenant_id IS NOT NULL`); n != 0 {
		t.Errorf("%d events with no owner got a tenant", n)
	}
	if got := queryInt64(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgname = 'audit_events_immutable' AND tgenabled = 'O'`); got != 1 {
		t.Error("the trigger audit_events_immutable is not enabled after the migration")
	}
	execFails(t, pool, "UPDATE on audit_events is not allowed", `UPDATE audit_events SET tenant_id = 1`)
	execFails(t, pool, "DELETE on audit_events is not allowed", `DELETE FROM audit_events`)
	var invitations *string
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('public.invitations')::text`).Scan(&invitations); err != nil || invitations != nil {
		t.Fatalf("invitations = %v, %v; this shape has no such table", invitations, err)
	}
	if got := strings.Join(triggers(t, pool, "memberships"), ","); got != "memberships_audit,memberships_audit_truncate" {
		t.Errorf("memberships triggers = %s", got)
	}

	// The Down part restores the schema of 00006 (with the triggers of 00012).
	migrate(t, url, fsys, 12)
	if after := auditSchema(t, pool); after != before {
		t.Errorf("the schema after Down differs from the schema before 00013:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	migrate(t, url, fsys, -1)
	wantTenant(t, pool, owned, personal)
}

// TestTenantTriggers covers the new step of audit_row_change and the two forms
// of audit_append.
func TestTenantTriggers(t *testing.T) {
	t.Parallel()
	pool, url := schemaDB(t)
	fsys := tenantShape(t, false)
	migrate(t, url, fsys, -1)
	exec(t, pool, `CREATE TABLE scoped (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, tenant_id bigint, user_id bigint, body text)`)
	exec(t, pool, `CREATE TABLE plain (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, user_id bigint, body text)`)
	exec(t, pool, `CREATE TRIGGER scoped_audit AFTER INSERT OR UPDATE OR DELETE ON scoped FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'id')`)
	exec(t, pool, `CREATE TRIGGER plain_audit AFTER INSERT OR UPDATE OR DELETE ON plain FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'id')`)
	before := triggerDefs(t, pool)

	fsys[tenantFile] = packFile(t, "audit", tenantFile)
	migrate(t, url, fsys, -1)
	after := triggerDefs(t, pool)
	for name, def := range before {
		if after[name] != def {
			t.Errorf("trigger %s changed:\nbefore %s\nafter  %s", name, def, after[name])
		}
	}

	t.Run("row changes", func(t *testing.T) {
		start := lastID(t, pool)
		exec(t, pool, `INSERT INTO scoped (tenant_id, user_id, body) VALUES (7, 3, 'a')`)
		exec(t, pool, `INSERT INTO scoped (tenant_id, user_id, body) VALUES (NULL, 3, 'b')`)
		exec(t, pool, `INSERT INTO plain (user_id, body) VALUES (3, 'c')`)
		exec(t, pool, `UPDATE scoped SET body = 'a2' WHERE body = 'a'`)
		exec(t, pool, `DELETE FROM scoped WHERE body = 'a2'`)
		got := events(t, pool, start)
		if len(got) != 5 {
			t.Fatalf("events = %+v, want 5", got)
		}
		for i, want := range []int64{7, 0, 0, 7, 7} {
			wantTenant(t, pool, start+int64(i)+1, want)
		}
		// The owner column keeps its meaning.
		if got[0].Owner == nil || *got[0].Owner != 3 || got[2].Owner == nil || *got[2].Owner != 3 {
			t.Errorf("owners = %v, %v; want 3", got[0].Owner, got[2].Owner)
		}
		wantChanges(t, got[0], `{"tenant_id":{"new":7},"user_id":{"new":3},"body":{"new":"a"}}`)
	})

	t.Run("audit_append", func(t *testing.T) {
		twelve := queryInt64(t, pool, `SELECT audit_append('export', 'scoped', '*', NULL, NULL, 'system', NULL, '', '', 'job', '', '')`)
		wantTenant(t, pool, twelve, 0)
		thirteen := queryInt64(t, pool, `SELECT audit_append('export', 'scoped', '*', NULL, NULL, 'system', NULL, '', '', 'job', '', '', 9)`)
		wantTenant(t, pool, thirteen, 9)
		none := queryInt64(t, pool, `SELECT audit_append('export', 'scoped', '*', NULL, NULL, 'system', NULL, '', '', 'job', '', '', NULL)`)
		wantTenant(t, pool, none, 0)
	})

	t.Run("memberships", func(t *testing.T) {
		user := queryInt64(t, pool, `INSERT INTO users (email, password_hash) VALUES ('bo@example.com', 'h') RETURNING id`)
		tenant := queryInt64(t, pool, `INSERT INTO tenants (name) VALUES ('a team') RETURNING id`)
		start := lastID(t, pool)
		exec(t, pool, fmt.Sprintf(`INSERT INTO memberships (tenant_id, user_id, role) VALUES (%d, %d, 'staff')`, tenant, user))
		got := events(t, pool, start)
		if len(got) != 1 || got[0].Table != "memberships" || got[0].RecordID != fmt.Sprintf("%d:%d", tenant, user) {
			t.Fatalf("membership events = %+v", got)
		}
		wantTenant(t, pool, start+1, tenant)
	})
}

// backfillBlock returns the DO block of 00013 between the backfill markers.
func backfillBlock(t *testing.T) string {
	t.Helper()
	text := string(packFile(t, "audit", tenantFile).Data)
	_, rest, ok := strings.Cut(text, "-- spinup:audit-backfill begin\n")
	if !ok {
		t.Fatal("00013 has no line -- spinup:audit-backfill begin")
	}
	block, _, ok := strings.Cut(rest, "-- spinup:audit-backfill end\n")
	if !ok {
		t.Fatal("00013 has no line -- spinup:audit-backfill end")
	}
	if !strings.Contains(block, "DO $$") {
		t.Fatalf("the backfill block holds no DO block:\n%s", block)
	}
	return block
}

// TestTenantBackfillFallback runs the backfill block as a role that does not own
// audit_events. The block raises the notice of ADR 0043 section 6.7, no error,
// and changes no event. As the owner, the same block sets the tenant.
func TestTenantBackfillFallback(t *testing.T) {
	t.Parallel()
	pool, url := schemaDB(t)
	migrate(t, url, tenantShape(t, true), -1)
	ctx := context.Background()
	ana := queryInt64(t, pool, `INSERT INTO users (email, password_hash) VALUES ('ana@example.com', 'h') RETURNING id`)
	personal := queryInt64(t, pool, `INSERT INTO tenants (name, personal_user_id) VALUES ('ana@example.com', $1) RETURNING id`, ana)
	// The form with 12 arguments writes an event with an owner and no tenant.
	event := queryInt64(t, pool, `SELECT audit_append('export', 'notes', '1', $1, NULL, 'user', $1, '', '', 'api', '', '')`, ana)
	wantTenant(t, pool, event, 0)

	var database string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	role := "r_" + database
	if len(role) > 63 {
		role = role[:63]
	}
	quoted := pgx.Identifier{role}.Sanitize()
	exec(t, pool, `CREATE ROLE `+quoted+` NOLOGIN`)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP ROLE IF EXISTS `+quoted) })
	exec(t, pool, `GRANT SELECT ON audit_events, tenants TO `+quoted)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `REVOKE ALL ON audit_events, tenants FROM `+quoted) })

	cfg, err := pgx.ParseConfig(pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var notices []string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, n.Message)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	block := backfillBlock(t)
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+quoted); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, block)
		return err
	})
	if err != nil {
		t.Fatalf("the backfill block as a role that does not own audit_events: %v", err)
	}
	mu.Lock()
	got := strings.Join(notices, "\n")
	mu.Unlock()
	if !strings.Contains(got, "audit: the tenant backfill of old events was skipped") {
		t.Errorf("notices = %q, want the skip notice", got)
	}
	wantTenant(t, pool, event, 0)
	if got := queryInt64(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgname = 'audit_events_immutable' AND tgenabled = 'O'`); got != 1 {
		t.Error("the trigger audit_events_immutable is not enabled after the skipped backfill")
	}

	// The owner runs the same block: the event gets the personal tenant.
	exec(t, pool, block)
	wantTenant(t, pool, event, personal)
	execFails(t, pool, "UPDATE on audit_events is not allowed", `UPDATE audit_events SET reason = 'x'`)
}

// TestTenantMemberTriggers covers each order of 00012 and 00006 before 00013.
func TestTenantMemberTriggers(t *testing.T) {
	t.Parallel()
	const want = "memberships_audit,memberships_audit_truncate"
	t.Run("00012 before 00006", func(t *testing.T) {
		t.Parallel()
		pool, url := schemaDB(t)
		fsys := tenantShape(t, true)
		audit := fsys["00006_audit_events.sql"]
		tenant := fsys[tenantFile]
		delete(fsys, "00006_audit_events.sql")
		delete(fsys, tenantFile)
		migrate(t, url, fsys, -1)
		if got := triggers(t, pool, "memberships"); len(got) != 0 {
			t.Fatalf("memberships triggers with no audit module = %v, want none", got)
		}
		fsys["00006_audit_events.sql"] = audit
		fsys[tenantFile] = tenant
		migrate(t, url, fsys, -1)
		if got := strings.Join(triggers(t, pool, "memberships"), ","); got != want {
			t.Fatalf("memberships triggers = %s, want %s", got, want)
		}
		defs := triggerDefs(t, pool)
		if def := defs["memberships.memberships_audit"]; !strings.Contains(def, "AFTER INSERT OR DELETE OR UPDATE") ||
			!strings.Contains(def, "FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'tenant_id,user_id')") {
			t.Errorf("memberships_audit = %s", def)
		}
		if def := defs["memberships.memberships_audit_truncate"]; !strings.Contains(def, "AFTER TRUNCATE") ||
			!strings.Contains(def, "FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate()") {
			t.Errorf("memberships_audit_truncate = %s", def)
		}
	})
	t.Run("00006 before 00012", func(t *testing.T) {
		t.Parallel()
		pool, url := schemaDB(t)
		fsys := tenantShape(t, true)
		// 00012 attached the triggers, and 00013 finds them.
		migrate(t, url, fsys, -1)
		if got := strings.Join(triggers(t, pool, "memberships"), ","); got != want {
			t.Fatalf("memberships triggers = %s, want %s", got, want)
		}
	})
}

// TestTenantInvitationTriggers covers the triggers of the table invitations of
// kit migration 00018 (ADR 0043 sections 3.4 and 6.8).
func TestTenantInvitationTriggers(t *testing.T) {
	t.Parallel()
	const want = "invitations_audit,invitations_audit_truncate"
	t.Run("table before 00013", func(t *testing.T) {
		t.Parallel()
		pool, url := schemaDB(t)
		fsys := tenantShape(t, false)
		migrate(t, url, fsys, -1)
		exec(t, pool, invitationsSQL)
		fsys[tenantFile] = packFile(t, "audit", tenantFile)
		migrate(t, url, fsys, -1)
		if got := strings.Join(triggers(t, pool, "invitations"), ","); got != want {
			t.Fatalf("invitations triggers = %s, want %s", got, want)
		}
		defs := triggerDefs(t, pool)
		if def := defs["invitations.invitations_audit"]; !strings.Contains(def, "AFTER INSERT OR DELETE OR UPDATE") ||
			!strings.Contains(def, "FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id', 'token_hash')") {
			t.Errorf("invitations_audit = %s", def)
		}
		if def := defs["invitations.invitations_audit_truncate"]; !strings.Contains(def, "AFTER TRUNCATE") ||
			!strings.Contains(def, "FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate()") {
			t.Errorf("invitations_audit_truncate = %s", def)
		}
		// An invitation event has the tenant of the row and hides the token hash.
		ana := queryInt64(t, pool, `INSERT INTO users (email, password_hash) VALUES ('ana@example.com', 'h') RETURNING id`)
		tenant := queryInt64(t, pool, `INSERT INTO tenants (name) VALUES ('a team') RETURNING id`)
		start := lastID(t, pool)
		exec(t, pool, fmt.Sprintf(`INSERT INTO invitations (tenant_id, email, role, token_hash, invited_by, expires_at)
			VALUES (%d, 'bo@example.com', 'staff', '\x0102', %d, now() + interval '7 days')`, tenant, ana))
		got := events(t, pool, start)
		if len(got) != 1 || got[0].Table != "invitations" || got[0].Owner != nil || !strings.Contains(got[0].Changes, `"token_hash": {"redacted": true}`) {
			t.Fatalf("invitation events = %+v", got)
		}
		wantTenant(t, pool, start+1, tenant)
	})
	t.Run("no table", func(t *testing.T) {
		t.Parallel()
		pool, url := schemaDB(t)
		migrate(t, url, tenantShape(t, true), -1)
		if n := queryInt64(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'invitations\_audit%'`); n != 0 {
			t.Errorf("invitations triggers with no table = %d, want 0", n)
		}
	})
	t.Run("triggers already there", func(t *testing.T) {
		t.Parallel()
		pool, url := schemaDB(t)
		fsys := tenantShape(t, false)
		migrate(t, url, fsys, -1)
		exec(t, pool, invitationsSQL)
		exec(t, pool, `CREATE TRIGGER invitations_audit AFTER INSERT OR UPDATE OR DELETE ON invitations
			FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id', 'token_hash')`)
		exec(t, pool, `CREATE TRIGGER invitations_audit_truncate AFTER TRUNCATE ON invitations
			FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate()`)
		fsys[tenantFile] = packFile(t, "audit", tenantFile)
		migrate(t, url, fsys, -1)
		if got := strings.Join(triggers(t, pool, "invitations"), ","); got != want {
			t.Fatalf("invitations triggers = %s, want %s", got, want)
		}
	})
}
