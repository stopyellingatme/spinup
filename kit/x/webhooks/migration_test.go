package webhooks_test

import (
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

const migrationFile = "00019_webhook_events.sql"

// TestMigrationFileMarkers checks the lint marker and the audit actor line of
// ADR 0043 section 3.7.
func TestMigrationFileMarkers(t *testing.T) {
	t.Parallel()
	kit := packsql.Kit(t, "webhooks")
	file, ok := kit[migrationFile]
	if !ok {
		t.Fatalf("the webhooks pack has no kit migration %s", migrationFile)
	}
	up, down, found := strings.Cut(string(file.Data), "-- +goose Down")
	if !found {
		t.Fatal("the migration has no Down part")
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
		t.Error("the Down part drops the table with no -- spinup:allow-destructive marker")
	}
	if strings.Contains(up, "audit_row_change") {
		t.Error("the table must get no audit trigger (ADR 0044 section 5.6)")
	}
}

// TestMigrationWebhookEvents applies kit migration 00019 after the kit
// migrations of auth and jobs (ADR 0044 section 5.1).
func TestMigrationWebhookEvents(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	kit := packsql.Kit(t, "auth", "jobs", "webhooks")
	if _, ok := kit[migrationFile]; !ok {
		t.Fatalf("the webhooks pack has no kit migration %s", migrationFile)
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00019")))
	ctx := t.Context()
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUpTo(ctx, 19); err != nil {
		t.Fatalf("up: %v", err)
	}

	indexes := map[string]string{
		"webhook_events_open_idx":      "(status, id) WHERE (status = ANY (ARRAY['pending'::text, 'failed'::text, 'unresolved'::text]))",
		"webhook_events_tenant_id_idx": "(tenant_id, id) WHERE (tenant_id IS NOT NULL)",
		"webhook_events_payload_idx":   "(received_at) WHERE (payload IS NOT NULL)",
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
	for _, name := range []string{
		"webhook_events_pkey", "webhook_events_source_check", "webhook_events_event_key_check",
		"webhook_events_event_type_check", "webhook_events_tenant_id_fkey", "webhook_events_status_check",
		"webhook_events_last_error_code_check", "webhook_events_last_error_check",
		"webhook_events_source_event_key_key", "webhook_events_pending_payload_check",
	} {
		if count(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'webhook_events'::regclass AND conname = $1`, name) != 1 {
			t.Errorf("the constraint %s does not exist", name)
		}
	}
	if count(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'webhook_events'::regclass AND NOT tgisinternal`) != 0 {
		t.Error("the table has a trigger")
	}

	tenant := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`))
	exec(t, pool, `INSERT INTO webhook_events (source, event_key, event_type, tenant_id, payload) VALUES ('test', 'evt_1', 'item_created', $1, '\x7b7d')`, tenant)
	refused := []struct{ name, sql, constraint string }{
		{"a second row with the same key", `INSERT INTO webhook_events (source, event_key, payload) VALUES ('test', 'evt_1', '\x00')`, "webhook_events_source_event_key_key"},
		{"a status outside the five names", `INSERT INTO webhook_events (source, event_key, payload, status) VALUES ('test', 'evt_2', '\x00', 'lost')`, "webhook_events_status_check"},
		{"a pending row with no payload", `INSERT INTO webhook_events (source, event_key) VALUES ('test', 'evt_3')`, "webhook_events_pending_payload_check"},
		{"an error code outside the pattern", `INSERT INTO webhook_events (source, event_key, payload, last_error_code) VALUES ('test', 'evt_4', '\x00', 'Bad-Code')`, "webhook_events_last_error_code_check"},
		{"an error text over 200 bytes", `INSERT INTO webhook_events (source, event_key, payload, last_error) VALUES ('test', 'evt_5', '\x00', repeat('x', 201))`, "webhook_events_last_error_check"},
		{"a source outside the pattern", `INSERT INTO webhook_events (source, event_key, payload) VALUES ('Test', 'evt_6', '\x00')`, "webhook_events_source_check"},
		{"an empty key", `INSERT INTO webhook_events (source, event_key, payload) VALUES ('test', '', '\x00')`, "webhook_events_event_key_check"},
		{"a type over 100 bytes", `INSERT INTO webhook_events (source, event_key, payload, event_type) VALUES ('test', 'evt_7', '\x00', repeat('t', 101))`, "webhook_events_event_type_check"},
	}
	for _, c := range refused {
		_, err := pool.Exec(ctx, c.sql)
		if err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: error %v, want the constraint %s", c.name, err, c.constraint)
		}
	}
	// A row that is not pending can lose its payload. An error text of 200 bytes fits.
	exec(t, pool, `INSERT INTO webhook_events (source, event_key, status, last_error_code, last_error) VALUES ('test', 'evt_8', 'done', 'row_upsert', repeat('x', 200))`)

	exec(t, pool, `DELETE FROM tenants WHERE id = $1`, tenant)
	if n := count(t, pool, `SELECT count(*) FROM webhook_events WHERE event_key = 'evt_1'`); n != 0 {
		t.Errorf("the delete of the tenant left %d events", n)
	}

	if err := m.KitDown(ctx); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_class WHERE relname = 'webhook_events'`); n != 0 {
		t.Error("the Down part did not drop the table")
	}
}
