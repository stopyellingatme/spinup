package connect_test

import (
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

const migrationFile = "00020_connect.sql"

// TestMigrationFileMarkers checks the lint marker and the audit actor line of ADR 0043 section 3.7.
func TestMigrationFileMarkers(t *testing.T) {
	t.Parallel()
	kit := packsql.Kit(t, "connect")
	file, ok := kit[migrationFile]
	if !ok || len(kit) != 1 {
		t.Fatalf("the connect pack has the kit migrations %v, want only %s", kit, migrationFile)
	}
	up, down, found := strings.Cut(string(file.Data), "-- +goose Down")
	if !found || !strings.HasPrefix(up, "-- +goose Up\n") {
		t.Fatal("the migration has no Up part or no Down part")
	}
	const actor = `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`
	if !strings.Contains(up, "-- spinup:safe") {
		t.Error("the Up part has no -- spinup:safe marker")
	}
	for name, part := range map[string]string{"Up": up, "Down": down} {
		var first string
		for line := range strings.SplitSeq(part, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
				first = line
				break
			}
		}
		if first != actor {
			t.Errorf("the first statement of the %s part is %q, want the audit actor line", name, first)
		}
	}
	if !strings.Contains(down, "-- spinup:allow-destructive") {
		t.Error("the Down part drops the tables with no -- spinup:allow-destructive marker")
	}
	if strings.Contains(up, "audit_row_change") || strings.Contains(strings.ToUpper(up), "CREATE TRIGGER") {
		t.Error("the tables must get no audit trigger (ADR 0049 section 2.10)")
	}
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func countSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// TestMigrationConnect applies kit migration 00020 after the kit migrations of auth (ADR 0049 section 2.1).
func TestMigrationConnect(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	// Stop at 00020 so KitDown tests its Down part.
	kit := packsql.Before(packsql.Kit(t, "auth", "connect"), "00021")
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00020")))
	ctx := t.Context()
	if n := countSQL(t, pool, `SELECT count(*) FROM pg_class WHERE relname IN ('connect_connections', 'connect_states')`); n != 0 {
		t.Fatalf("the tables exist before the migration: %d", n)
	}
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUp(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	indexes := map[string]string{
		"connect_connections_account_idx": "USING btree (account_id, provider)",
		"connect_states_user_idx":         "USING btree (user_id, tenant_id, provider)",
	}
	for name, want := range indexes {
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_indexdef(to_regclass($1))`, name).Scan(&def); err != nil {
			t.Fatalf("index %s: %v", name, err)
		}
		if !strings.HasSuffix(def, want) {
			t.Errorf("index %s = %q, want the suffix %q", name, def, want)
		}
	}
	for table, names := range map[string][]string{
		"connect_connections": {"connect_connections_pkey", "connect_connections_tenant_id_fkey", "connect_connections_provider_check",
			"connect_connections_account_id_check", "connect_connections_account_label_check", "connect_connections_status_check",
			"connect_connections_reason_check", "connect_connections_connected_by_fkey", "connect_connections_account_key",
			"connect_connections_tenant_id_id_key", "connect_connections_active_check", "connect_connections_tokens_check"},
		"connect_states": {"connect_states_pkey", "connect_states_digest_check", "connect_states_tenant_id_fkey", "connect_states_user_id_fkey"},
	} {
		for _, name := range names {
			if countSQL(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND conname = $2`, table, name) != 1 {
				t.Errorf("the constraint %s of %s does not exist", name, table)
			}
		}
		if countSQL(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = $1::regclass AND NOT tgisinternal`, table) != 0 {
			t.Errorf("the table %s has a trigger", table)
		}
	}

	tenant := countSQL(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`)
	user := countSQL(t, pool, `INSERT INTO users (email, password_hash) VALUES ('admin@example.com', 'unused') RETURNING id`)
	id := countSQL(t, pool, `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token, connected_by) VALUES ($1, 'calendar', 'acc-1', 'sealed', $2) RETURNING id`, tenant, user)
	if g := countSQL(t, pool, `SELECT generation FROM connect_connections WHERE id = $1`, id); g != 1 {
		t.Errorf("a new row has generation %d, want 1", g)
	}
	execSQL(t, pool, `INSERT INTO connect_states (state_digest, tenant_id, user_id, provider, expires_at) VALUES (decode(repeat('ab', 32), 'hex'), $1, $2, 'calendar', now())`, tenant, user)
	refused := []struct{ name, sql, constraint string }{
		{"a second row for the account", `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token) VALUES ($1, 'calendar', 'acc-1', 'x')`, "connect_connections_account_key"},
		{"an active row with no access token", `INSERT INTO connect_connections (tenant_id, provider, account_id) VALUES ($1, 'calendar', 'acc-2')`, "connect_connections_active_check"},
		{"a needs_reconnect row with an access token", `INSERT INTO connect_connections (tenant_id, provider, account_id, status, access_token) VALUES ($1, 'calendar', 'acc-3', 'needs_reconnect', 'x')`, "connect_connections_tokens_check"},
		{"a revoked row with a refresh token", `INSERT INTO connect_connections (tenant_id, provider, account_id, status, refresh_token) VALUES ($1, 'calendar', 'acc-4', 'revoked', 'x')`, "connect_connections_tokens_check"},
		{"a status outside the three names", `INSERT INTO connect_connections (tenant_id, provider, account_id, status) VALUES ($1, 'calendar', 'acc-5', 'paused')`, "connect_connections_status_check"},
		{"a reason outside the pattern", `INSERT INTO connect_connections (tenant_id, provider, account_id, status, reason) VALUES ($1, 'calendar', 'acc-6', 'revoked', 'Bad Reason')`, "connect_connections_reason_check"},
		{"a provider outside the pattern", `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token) VALUES ($1, 'Calendar', 'acc-7', 'x')`, "connect_connections_provider_check"},
		{"an empty account ID", `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token) VALUES ($1, 'calendar', '', 'x')`, "connect_connections_account_id_check"},
		{"a label over 200 bytes", `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token, account_label) VALUES ($1, 'calendar', 'acc-8', 'x', repeat('l', 201))`, "connect_connections_account_label_check"},
		{"a digest of 31 bytes", `INSERT INTO connect_states (state_digest, tenant_id, user_id, provider, expires_at) VALUES (decode(repeat('cd', 31), 'hex'), $1, 1, 'calendar', now())`, "connect_states_digest_check"},
	}
	for _, c := range refused {
		_, err := pool.Exec(ctx, c.sql, tenant)
		if err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: error %v, want the constraint %s", c.name, err, c.constraint)
		}
	}
	// A row that is not active and holds no token, and a reason in the pattern, are valid.
	execSQL(t, pool, `INSERT INTO connect_connections (tenant_id, provider, account_id, status, reason) VALUES ($1, 'calendar', 'acc-9', 'needs_reconnect', 'invalid_grant')`, tenant)

	execSQL(t, pool, `DELETE FROM users WHERE id = $1`, user)
	if n := countSQL(t, pool, `SELECT count(*) FROM connect_connections WHERE id = $1 AND connected_by IS NULL`, id); n != 1 {
		t.Error("the delete of the user did not set connected_by to NULL")
	}
	if n := countSQL(t, pool, `SELECT count(*) FROM connect_states`); n != 0 {
		t.Errorf("the delete of the user left %d states", n)
	}
	user = countSQL(t, pool, `INSERT INTO users (email, password_hash) VALUES ('admin-2@example.com', 'unused') RETURNING id`)
	execSQL(t, pool, `INSERT INTO connect_states (state_digest, tenant_id, user_id, provider, expires_at) VALUES (decode(repeat('ef', 32), 'hex'), $1, $2, 'calendar', now())`, tenant, user)
	execSQL(t, pool, `DELETE FROM tenants WHERE id = $1`, tenant)
	if n := countSQL(t, pool, `SELECT (SELECT count(*) FROM connect_connections) + (SELECT count(*) FROM connect_states)`); n != 0 {
		t.Errorf("the delete of the tenant left %d rows", n)
	}

	if err := m.KitDown(ctx); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := countSQL(t, pool, `SELECT count(*) FROM pg_class WHERE relname IN ('connect_connections', 'connect_states')`); n != 0 {
		t.Error("the Down part did not drop both tables")
	}
}
