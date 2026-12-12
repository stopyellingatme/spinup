package sms_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

const migrationFile = "00021_sms.sql"

// TestMigrationFileMarkers checks the lint marker and the audit actor line of
// ADR 0043 section 3.7.
func TestMigrationFileMarkers(t *testing.T) {
	t.Parallel()
	kit := packsql.Kit(t, "sms")
	file, ok := kit[migrationFile]
	if !ok {
		t.Fatalf("the sms pack has no kit migration %s", migrationFile)
	}
	if len(kit) != 2 {
		t.Errorf("the sms pack has %d kit migrations, want 2 (00021 and 00022)", len(kit))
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
		t.Error("the Down part drops the tables with no -- spinup:allow-destructive marker")
	}
	if strings.Contains(up, "audit_row_change") {
		t.Error("the tables must get no audit trigger (ADR 0050 section 8.9)")
	}
}

// TestMigrationSMS applies kit migration 00021 after the kit migrations of
// auth, jobs, and webhooks (ADR 0050 section 8.1).
func TestMigrationSMS(t *testing.T) {
	t.Parallel()
	needDB(t)
	kit := packsql.Before(packsql.Kit(t, "auth", "jobs", "webhooks", "sms"), "00022")
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00021")))
	ctx := t.Context()
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUp(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	indexes := map[string]string{
		"sms_numbers_tenant_id_idx": "USING btree (tenant_id)",
		"sms_consent_number_idx":    "USING btree (tenant_id, number, id DESC)",
		"sms_consent_proof_key":     "USING btree (tenant_id, number, kind, source, source_ref) WHERE ((kind = 'opt_in'::text) OR (source = 'inbound'::text))",
		"sms_messages_limit_idx":    "USING btree (tenant_id, created_at)",
		"sms_messages_open_idx":     "USING btree (claimed_at) WHERE (status = 'sending'::text)",
		"sms_messages_prune_idx":    "USING btree (finished_at) WHERE ((pruned_at IS NULL) AND (status <> 'sending'::text))",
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
	if !strings.HasPrefix(indexDef(t, pool, "sms_consent_proof_key"), "CREATE UNIQUE INDEX") {
		t.Error("the index sms_consent_proof_key is not unique")
	}
	constraints := map[string][]string{
		"sms_numbers": {"sms_numbers_pkey", "sms_numbers_number_check", "sms_numbers_tenant_id_fkey"},
		"sms_consent": {"sms_consent_pkey", "sms_consent_tenant_id_fkey", "sms_consent_number_check", "sms_consent_kind_check",
			"sms_consent_source_check", "sms_consent_source_ref_check", "sms_consent_opt_in_ref_check"},
		"sms_inbound_keys": {"sms_inbound_keys_pkey", "sms_inbound_keys_source_check", "sms_inbound_keys_event_key_check"},
		"sms_messages": {"sms_messages_pkey", "sms_messages_tenant_id_fkey", "sms_messages_key_check", "sms_messages_to_number_check",
			"sms_messages_from_number_check", "sms_messages_status_check", "sms_messages_error_code_check",
			"sms_messages_provider_id_check", "sms_messages_tenant_key_key", "sms_messages_sending_check"},
	}
	for table, names := range constraints {
		for _, name := range names {
			if count(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND conname = $2`, table, name) != 1 {
				t.Errorf("the constraint %s of %s does not exist", name, table)
			}
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'sms_inbound_keys'::regclass AND contype = 'f'`); n != 0 {
		t.Errorf("sms_inbound_keys has %d foreign keys, want none", n)
	}
	triggers := map[string]string{
		"sms_consent_order":          "BEFORE INSERT ON public.sms_consent FOR EACH ROW EXECUTE FUNCTION sms_consent_order()",
		"sms_consent_guard":          "BEFORE DELETE OR UPDATE ON public.sms_consent FOR EACH ROW EXECUTE FUNCTION sms_consent_guard()",
		"sms_consent_guard_truncate": "BEFORE TRUNCATE ON public.sms_consent FOR EACH STATEMENT EXECUTE FUNCTION sms_consent_guard()",
	}
	for name, want := range triggers {
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgname = $1`, name).Scan(&def); err != nil {
			t.Fatalf("trigger %s: %v", name, err)
		}
		if !strings.HasSuffix(def, want) {
			t.Errorf("trigger %s = %q, want the suffix %q", name, def, want)
		}
	}
	for _, table := range []string{"sms_numbers", "sms_inbound_keys", "sms_messages"} {
		if n := count(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = $1::regclass AND NOT tgisinternal`, table); n != 0 {
			t.Errorf("the table %s has %d triggers, want none", table, n)
		}
	}

	a := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`))
	b := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant B') RETURNING id`))
	exec(t, pool, `INSERT INTO sms_numbers (number, tenant_id) VALUES ('+15555550111', $1)`, a)
	exec(t, pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'opt_in', 'form', 'f1')`, a)
	exec(t, pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'inbound', 'm1')`, a)
	exec(t, pool, `INSERT INTO sms_inbound_keys (source, event_key, event_id) VALUES ('test_sms', 'm1', 7)`)
	exec(t, pool, `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body) VALUES ($1, 'k1', '+15555550100', '+15555550111', 'Synthetic')`, a)
	// Two stop rows of the source provider with one reference both pass, and so do two app stops.
	exec(t, pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'provider', '21610')`, a)
	exec(t, pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'provider', '21610')`, a)
	// A row of another kind with the same inbound reference passes.
	exec(t, pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'help', 'inbound', 'm1')`, a)
	// A finished row needs no body and no number.
	exec(t, pool, `INSERT INTO sms_messages (tenant_id, idempotency_key, from_number, status) VALUES ($1, 'k9', '+15555550111', 'sent')`, a)

	refused := []struct{ name, sql, constraint string }{
		{"a second opt-in with the same proof", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'opt_in', 'form', 'f1')`, "sms_consent_proof_key"},
		{"a second inbound row with the same kind and reference", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'inbound', 'm1')`, "sms_consent_proof_key"},
		{"a second text with the same key", `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body) VALUES ($1, 'k1', '+15555550101', '+15555550111', 'Synthetic')`, "sms_messages_tenant_key_key"},
		{"a tenant number with no plus sign", `INSERT INTO sms_numbers (number, tenant_id) VALUES ('15555550112', $1)`, "sms_numbers_number_check"},
		{"a ledger number with a zero first digit", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+05555550100', 'stop', 'call', '')`, "sms_consent_number_check"},
		{"a recipient number that is too short", `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body) VALUES ($1, 'k2', '+155555', '+15555550111', 'Synthetic')`, "sms_messages_to_number_check"},
		{"a sender number that is too long", `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body) VALUES ($1, 'k3', '+15555550100', '+1555555011112345', 'Synthetic')`, "sms_messages_from_number_check"},
		{"an opt-in with an empty reference", `INSERT INTO sms_consent (tenant_id, number, kind, source) VALUES ($1, '+15555550101', 'opt_in', 'form')`, "sms_consent_opt_in_ref_check"},
		{"a sending row with no body", `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number) VALUES ($1, 'k4', '+15555550100', '+15555550111')`, "sms_messages_sending_check"},
		{"a sending row with no number", `INSERT INTO sms_messages (tenant_id, idempotency_key, from_number, body) VALUES ($1, 'k5', '+15555550111', 'Synthetic')`, "sms_messages_sending_check"},
		{"a status outside the names", `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body, status) VALUES ($1, 'k6', '+15555550100', '+15555550111', 'Synthetic', 'queued')`, "sms_messages_status_check"},
		{"a kind outside the names", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'maybe', 'call', 'x')`, "sms_consent_kind_check"},
		{"a source outside the pattern", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'Call', 'x')`, "sms_consent_source_check"},
		{"a reference over 200 bytes", `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, '+15555550100', 'stop', 'call', repeat('r', 201))`, "sms_consent_source_ref_check"},
		{"an error code outside the pattern", `INSERT INTO sms_messages (tenant_id, idempotency_key, from_number, status, error_code) VALUES ($1, 'k7', '+15555550111', 'failed', 'Bad-Code')`, "sms_messages_error_code_check"},
		{"an empty key", `INSERT INTO sms_messages (tenant_id, idempotency_key, from_number, status) VALUES ($1, '', '+15555550111', 'sent')`, "sms_messages_key_check"},
	}
	for _, c := range refused {
		_, err := pool.Exec(ctx, c.sql, a)
		if err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: error %v, want the constraint %s", c.name, err, c.constraint)
		}
	}
	_, err = pool.Exec(ctx, `INSERT INTO sms_inbound_keys (source, event_key, event_id) VALUES ('test_sms', 'm1', 8)`)
	if err == nil || !strings.Contains(err.Error(), "sms_inbound_keys_pkey") {
		t.Errorf("a second key row: error %v, want the constraint sms_inbound_keys_pkey", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sms_numbers (number, tenant_id) VALUES ('+15555550111', $1)`, b)
	if err == nil || !strings.Contains(err.Error(), "sms_numbers_pkey") {
		t.Errorf("a number of tenant A for tenant B: error %v, want the constraint sms_numbers_pkey", err)
	}

	if err := m.KitDown(ctx); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_class WHERE relname IN ('sms_numbers', 'sms_consent', 'sms_inbound_keys', 'sms_messages')`); n != 0 {
		t.Errorf("the Down part left %d tables", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM pg_proc WHERE proname IN ('sms_consent_order', 'sms_consent_guard')`); n != 0 {
		t.Errorf("the Down part left %d functions", n)
	}
}

func indexDef(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name string) string {
	t.Helper()
	var def string
	if err := pool.QueryRow(t.Context(), `SELECT pg_get_indexdef(to_regclass($1))`, name).Scan(&def); err != nil {
		t.Fatal(err)
	}
	return def
}

// TestLedgerAppendOnly checks the guard of ADR 0050 section 8.8.
func TestLedgerAppendOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.optIn(f.A, person1, "f1")
	f.optOut(f.A, person1, "c1")
	const guard = "sms_consent is append-only"
	for _, sql := range []string{
		`UPDATE sms_consent SET kind = 'opt_in' WHERE kind = 'stop'`,
		`DELETE FROM sms_consent WHERE kind = 'stop'`,
		`TRUNCATE sms_consent`,
		`TRUNCATE sms_consent CASCADE`,
	} {
		if _, err := f.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), guard) {
			t.Errorf("%s: error %v, want the error of the guard", sql, err)
		}
	}
	// A trigger of another table cannot remove a row either.
	exec(t, f.pool, `CREATE TABLE app_cleanup (id int)`)
	exec(t, f.pool, `CREATE FUNCTION app_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM sms_consent WHERE kind = 'stop';
    RETURN NEW;
END $$`)
	exec(t, f.pool, `CREATE TRIGGER app_cleanup AFTER INSERT ON app_cleanup FOR EACH ROW EXECUTE FUNCTION app_cleanup()`)
	if _, err := f.pool.Exec(ctx, `INSERT INTO app_cleanup VALUES (1)`); err == nil || !strings.Contains(err.Error(), guard) {
		t.Errorf("a delete from a trigger of another table: error %v, want the error of the guard", err)
	}
	if n := f.count(`SELECT count(*) FROM sms_consent`); n != 2 {
		t.Errorf("the ledger holds %d rows, want 2", n)
	}
	if st := f.state(f.A, person1); st.Allowed || st.Kind != "stop" {
		t.Errorf("state = %+v, want the stop", st)
	}
}

// TestTenantDeleteRemovesRows checks that the delete of a tenant removes its
// ledger rows, texts, and numbers, at two levels, and keeps the key rows.
func TestTenantDeleteRemovesRows(t *testing.T) {
	t.Parallel()
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			ctx := t.Context()
			for _, id := range []int64{f.A, f.B} {
				f.optIn(id, person1, "f1")
				f.optOut(id, person1, "c1")
			}
			f.optIn(f.A, person1, "f2")
			f.optIn(f.B, person1, "f2")
			if _, err := f.send(f.A, msg("k1")); err != nil {
				t.Fatal(err)
			}
			exec(t, f.pool, `INSERT INTO sms_inbound_keys (source, event_key, event_id) VALUES ('test_sms', 'm1', 1)`)
			tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, f.A); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("delete the tenant: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			for table, want := range map[string]int{"sms_consent": 0, "sms_messages": 0, "sms_numbers": 0} {
				if n := f.count(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, f.A); n != want {
					t.Errorf("%s holds %d rows of the deleted tenant", table, n)
				}
			}
			if n := f.count(`SELECT count(*) FROM sms_consent WHERE tenant_id = $1`, f.B); n != 3 {
				t.Errorf("the ledger of tenant B holds %d rows, want 3", n)
			}
			if n := f.count(`SELECT count(*) FROM sms_inbound_keys`); n != 1 {
				t.Errorf("sms_inbound_keys holds %d rows, want 1", n)
			}
		})
	}
}

// TestLedgerOrder checks that the IDs of one number follow the order of the commits (ADR 0050 section 6.8).
func TestLedgerOrder(t *testing.T) {
	t.Parallel()
	const wait = 300 * time.Millisecond
	t.Run("a stop opens first", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := t.Context()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, $2, 'stop', 'call', 'c1')`, f.A, person1); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- f.svc.OptIn(ctx, f.pool, f.A, person1, "form", "f1") }()
		select {
		case err := <-done:
			t.Fatalf("OptIn returned (%v) while the stop was open", err)
		case <-time.After(wait):
		}
		// Another number, and the same number in another tenant, do not wait.
		quick, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := f.svc.OptIn(quick, f.pool, f.A, person2, "form", "f1"); err != nil {
			t.Fatalf("OptIn for another number: %v", err)
		}
		if err := f.svc.OptIn(quick, f.pool, f.B, person1, "form", "f1"); err != nil {
			t.Fatalf("OptIn in another tenant: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		list := f.ledger(f.A, person1)
		if len(list) != 2 || list[0].Kind != "stop" || list[1].Kind != "opt_in" || list[1].ID <= list[0].ID {
			t.Fatalf("ledger = %+v, want the stop and then the opt-in", list)
		}
		if st := f.state(f.A, person1); !st.Allowed {
			t.Errorf("state = %+v, want allowed", st)
		}
	})
	t.Run("an opt-in opens first", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := t.Context()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := f.svc.OptIn(ctx, tx, f.A, person1, "form", "f1"); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := f.pool.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, $2, 'stop', 'call', 'c1')`, f.A, person1)
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("the stop returned (%v) while the opt-in was open", err)
		case <-time.After(wait):
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		list := f.ledger(f.A, person1)
		if len(list) != 2 || list[0].Kind != "opt_in" || list[1].Kind != "stop" || list[1].ID <= list[0].ID {
			t.Fatalf("ledger = %+v, want the opt-in and then the stop", list)
		}
		if st := f.state(f.A, person1); st.Allowed {
			t.Errorf("state = %+v, want not allowed", st)
		}
	})
}
