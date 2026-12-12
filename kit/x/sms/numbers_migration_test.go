package sms_test

import (
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

const ordersMigrationFile = "00022_sms_number_orders.sql"

// TestOrdersMigrationFile checks the markers of ADR 0043 section 3.7 and the rules of ADR 0054 sections 6.3 and 6.8.
func TestOrdersMigrationFile(t *testing.T) {
	t.Parallel()
	file, ok := packsql.Kit(t, "sms")[ordersMigrationFile]
	if !ok {
		t.Fatalf("the sms pack has no kit migration %s", ordersMigrationFile)
	}
	up, down, found := strings.Cut(string(file.Data), "-- +goose Down")
	if !found {
		t.Fatal("the migration has no Down part")
	}
	const actor = `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`
	if !strings.Contains(up, "-- spinup:safe") || !strings.Contains(down, "-- spinup:allow-destructive") {
		t.Error("the migration lacks the lint markers")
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
	var statements strings.Builder
	for line := range strings.SplitSeq(up, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statements.WriteString(line + "\n")
		}
	}
	for _, unwanted := range []string{"audit_row_change", "CASCADE", "TRIGGER"} {
		if strings.Contains(strings.ToUpper(statements.String()), strings.ToUpper(unwanted)) {
			t.Errorf("the Up part holds %s", unwanted)
		}
	}
}

// TestOrdersMigration applies kit migration 00022 after 00021 and rolls it back.
func TestOrdersMigration(t *testing.T) {
	t.Parallel()
	needDB(t)
	kit := packsql.Before(packsql.Kit(t, "auth", "jobs", "webhooks", "sms"), "00023")
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00022")))
	ctx := t.Context()
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUp(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	for name, want := range map[string]string{
		"sms_number_orders_live_number_idx": "CREATE UNIQUE INDEX sms_number_orders_live_number_idx ON public.sms_number_orders USING btree (number) WHERE (status = ANY (ARRAY['started'::text, 'bought'::text, 'unknown'::text, 'releasing'::text]))",
		"sms_number_orders_open_idx":        "CREATE INDEX sms_number_orders_open_idx ON public.sms_number_orders USING btree (updated_at) WHERE (status = ANY (ARRAY['started'::text, 'unknown'::text, 'releasing'::text]))",
	} {
		if got := indexDef(t, pool, name); got != want {
			t.Errorf("index %s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"sms_number_orders_pkey", "sms_number_orders_tenant_id_fkey", "sms_number_orders_key_check", "sms_number_orders_number_check",
		"sms_number_orders_status_check", "sms_number_orders_claim_tag_check", "sms_number_orders_inbound_url_check", "sms_number_orders_key_unique"} {
		if count(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'sms_number_orders'::regclass AND conname = $1`, name) != 1 {
			t.Errorf("the constraint %s does not exist", name)
		}
	}
	// The foreign key has no ON DELETE CASCADE: the action is NO ACTION.
	if n := count(t, pool, `SELECT count(*) FROM pg_constraint WHERE conname = 'sms_number_orders_tenant_id_fkey' AND confdeltype = 'a'`); n != 1 {
		t.Error("the foreign key of the tenant is not ON DELETE NO ACTION")
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'sms_number_orders'::regclass AND NOT tgisinternal`); n != 0 {
		t.Errorf("the table has %d triggers, want none", n)
	}
	a := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`))
	const row = `INSERT INTO sms_number_orders (tenant_id, key, number, status, claim_tag, inbound_url) VALUES ($1, $2, $3, $4, $5, 'https://hooks.example.test/x')`
	const tag = "order-0123456789abcdef0123456789abcdef"
	exec(t, pool, row, a, "k1", ord1, "unknown", tag)
	exec(t, pool, row, a, "k2", ord2, "failed", tag)
	exec(t, pool, row, a, "k3", ord2, "released", tag)
	for _, c := range []struct {
		name, key, number, status, tag, constraint string
	}{
		{"the same key", "k1", ord3, "started", tag, "sms_number_orders_key_unique"},
		{"a second live order of a number", "k4", ord1, "bought", tag, "sms_number_orders_live_number_idx"},
		{"an empty key", "", ord3, "started", tag, "sms_number_orders_key_check"},
		{"a key over 200 bytes", strings.Repeat("k", 201), ord3, "started", tag, "sms_number_orders_key_check"},
		{"a number with no plus sign", "k5", "15555550143", "started", tag, "sms_number_orders_number_check"},
		{"a status outside the names", "k6", ord3, "queued", tag, "sms_number_orders_status_check"},
		{"a tag in another form", "k7", ord3, "started", "order-XYZ", "sms_number_orders_claim_tag_check"},
	} {
		_, err := pool.Exec(ctx, row, a, c.key, c.number, c.status, c.tag)
		if err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: error %v, want the constraint %s", c.name, err, c.constraint)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sms_number_orders (tenant_id, key, number, status, claim_tag, inbound_url) VALUES ($1, 'k8', $2, 'started', $3, '')`, a, ord3, tag); err == nil ||
		!strings.Contains(err.Error(), "sms_number_orders_inbound_url_check") {
		t.Errorf("an empty inbound address: error %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, a); err == nil || !strings.Contains(err.Error(), "sms_number_orders_tenant_id_fkey") {
		t.Errorf("the delete of a tenant with orders: error %v, want the foreign key", err)
	}
	if err := m.KitDown(ctx); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_class WHERE relname = 'sms_number_orders'`); n != 0 {
		t.Error("the Down part left the table")
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_class WHERE relname = 'sms_numbers'`); n != 1 {
		t.Error("the Down part of 00022 removed a table of 00021")
	}
}
