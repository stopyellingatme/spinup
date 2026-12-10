package billing

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func mExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func mInt(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func mText(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// mTrigger returns the definition of the trigger, or an empty string.
func mTrigger(t *testing.T, pool *pgxpool.Pool, table, name string) string {
	t.Helper()
	var def string
	err := pool.QueryRow(t.Context(), `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = to_regclass($1) AND tgname = $2`, table, name).Scan(&def)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return def
}

// eventsShape describes the columns and constraints of billing_events.
const eventsShape = `SELECT (SELECT string_agg(column_name || ':' || data_type || ':' || is_nullable, ',' ORDER BY ordinal_position)
    FROM information_schema.columns WHERE table_name = 'billing_events')
  || '|' || (SELECT string_agg(pg_get_constraintdef(oid), ',' ORDER BY conname) FROM pg_constraint WHERE conrelid = 'billing_events'::regclass)`

// TestMigrationBillingTenant applies kit migration 00017 to the billing rows of the
// schema before it (ADR 0043 sections 3.3, 3.6, and 12.1).
func TestMigrationBillingTenant(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	tables := []string{"billing_customers", "billing_subscriptions", "billing_entitlements", "billing_usage_reports"}
	for _, withAudit := range []bool{false, true} {
		t.Run(map[bool]string{false: "billing", true: "billing and audit"}[withAudit], func(t *testing.T) {
			t.Parallel()
			packs := []string{"auth", "apikeys", "billing"}
			if withAudit {
				packs = append(packs, "audit")
			}
			kit := packsql.Kit(t, packs...)
			// Each KitDown below runs the Down part of 00017, so the kit stops before
			// kit migration 00018 of the auth pack.
			delete(kit, "00018_invitations.sql")
			// The same holds for the kit migration 00023 of the billing pack (ADR 0052 section 10.1).
			delete(kit, "00023_billing_usage.sql")
			if _, ok := kit["00017_billing_tenant.sql"]; !ok {
				t.Fatal("the billing pack has no kit migration 00017_billing_tenant.sql")
			}
			pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00017")))
			ctx := t.Context()

			// The users of the schema before the move: each one has a personal tenant,
			// as kit auth makes it. A team tenant moves the tenant IDs past the user IDs.
			team := mInt(t, pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
			mExec(t, pool, `SELECT setval(pg_get_serial_sequence('tenants', 'id'), $1 + 100)`, team)
			user := func(email string) (int64, int64) {
				t.Helper()
				id := mInt(t, pool, `INSERT INTO users (email, password_hash) VALUES ($1, 'unused') RETURNING id`, email)
				tenant := mInt(t, pool, `INSERT INTO tenants (name, personal_user_id) VALUES ($1, $2) RETURNING id`, email, id)
				mExec(t, pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, '')`, tenant, id)
				return id, tenant
			}
			payer, payerTenant := user("payer@example.com")
			other, otherTenant := user("other@example.com")
			mExec(t, pool, `INSERT INTO billing_customers (user_id, customer_id) VALUES ($1, 'cus_a'), ($2, 'cus_b')`, payer, other)
			mExec(t, pool, `INSERT INTO billing_subscriptions (id, user_id, customer_id, status, plan) VALUES ('sub_a', $1, 'cus_a', 'active', 'pro')`, payer)
			mExec(t, pool, `INSERT INTO billing_entitlements (user_id, plan, features, status) VALUES ($1, 'pro', '{export}', 'active')`, payer)
			mExec(t, pool, `INSERT INTO billing_usage_reports (user_id, day, reported) VALUES ($1, '2026-11-07', 12), ($2, '2026-11-07', 3)`, payer, other)
			mExec(t, pool, `INSERT INTO billing_events (event_id, type, customer_id) VALUES ('evt_1', 'customer.subscription.updated', 'cus_a')`)
			shape := mText(t, pool, eventsShape)
			var events int64
			if withAudit {
				events = mInt(t, pool, `SELECT count(*) FROM audit_events`)
			}

			m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			if err := m.KitUp(ctx); err != nil {
				t.Fatalf("up: %v", err)
			}

			for _, row := range []struct {
				sql    string
				arg    any
				tenant int64
			}{
				{`SELECT tenant_id FROM billing_customers WHERE customer_id = $1`, "cus_a", payerTenant},
				{`SELECT tenant_id FROM billing_customers WHERE customer_id = $1`, "cus_b", otherTenant},
				{`SELECT tenant_id FROM billing_subscriptions WHERE id = $1`, "sub_a", payerTenant},
				{`SELECT tenant_id FROM billing_entitlements WHERE user_id = $1`, payer, payerTenant},
				{`SELECT tenant_id FROM billing_usage_reports WHERE user_id = $1`, payer, payerTenant},
				{`SELECT tenant_id FROM billing_usage_reports WHERE user_id = $1`, other, otherTenant},
			} {
				if got := mInt(t, pool, row.sql, row.arg); got != row.tenant {
					t.Errorf("%s (%v) = %d, want %d", row.sql, row.arg, got, row.tenant)
				}
			}
			// Each customer_id and each user_id stays in its row.
			if got := mInt(t, pool, `SELECT user_id FROM billing_customers WHERE customer_id = 'cus_a'`); got != payer {
				t.Errorf("user_id of cus_a = %d, want %d", got, payer)
			}
			pkey := func(table string) string {
				return mText(t, pool, `SELECT string_agg(a.attname, ',' ORDER BY array_position(i.indkey, a.attnum)) FROM pg_index AS i
    JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
    WHERE i.indrelid = $1::regclass AND i.indisprimary`, table)
			}
			nullable := func(table, column string) string {
				return mText(t, pool, `SELECT is_nullable FROM information_schema.columns WHERE table_name = $1 AND column_name = $2`, table, column)
			}
			userKeys := func(table string) int64 {
				return mInt(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND contype = 'f' AND confrelid = 'users'::regclass`, table)
			}
			wantKeys := map[string]string{"billing_customers": "tenant_id", "billing_subscriptions": "id", "billing_entitlements": "tenant_id", "billing_usage_reports": "tenant_id,day"}
			for _, table := range tables {
				if got := pkey(table); got != wantKeys[table] {
					t.Errorf("primary key of %s = %q, want %q", table, got, wantKeys[table])
				}
				if nullable(table, "user_id") != "YES" || nullable(table, "tenant_id") != "NO" {
					t.Errorf("%s: user_id nullable %q, tenant_id nullable %q", table, nullable(table, "user_id"), nullable(table, "tenant_id"))
				}
				if n := userKeys(table); n != 0 {
					t.Errorf("%s has %d foreign keys to users, want 0", table, n)
				}
			}
			if n := mInt(t, pool, `SELECT count(*) FROM pg_indexes WHERE indexname = 'billing_subscriptions_tenant_id_idx'`); n != 1 {
				t.Error("the index billing_subscriptions_tenant_id_idx is missing")
			}
			if got := mText(t, pool, eventsShape); got != shape {
				t.Errorf("billing_events changed:\n%s\nwant:\n%s", got, shape)
			}
			if withAudit {
				if n := mInt(t, pool, `SELECT count(*) FROM audit_events`); n != events {
					t.Errorf("audit events after the backfill = %d, want %d", n, events)
				}
				for table, args := range map[string]string{"billing_customers": "('', 'tenant_id')", "billing_subscriptions": "('', 'id')", "billing_entitlements": "('', 'tenant_id')"} {
					if def := mTrigger(t, pool, table, table+"_audit"); !strings.Contains(def, "audit_row_change"+args) {
						t.Errorf("%s_audit = %q, want the arguments %s", table, def, args)
					}
					if mTrigger(t, pool, table, table+"_audit_truncate") == "" {
						t.Errorf("the trigger %s_audit_truncate is missing", table)
					}
				}
				// A write after the move records the tenant of the row.
				mExec(t, pool, `UPDATE billing_entitlements SET plan = 'free' WHERE tenant_id = $1`, payerTenant)
				if got := mInt(t, pool, `SELECT tenant_id FROM audit_events WHERE table_name = 'billing_entitlements' ORDER BY id DESC LIMIT 1`); got != payerTenant {
					t.Errorf("audit tenant of the entitlement change = %d, want %d", got, payerTenant)
				}
				mExec(t, pool, `UPDATE billing_entitlements SET plan = 'pro' WHERE tenant_id = $1`, payerTenant)
			} else if mTrigger(t, pool, "billing_entitlements", "billing_entitlements_audit") != "" {
				t.Error("the entitlement trigger exists without the audit module")
			}

			// A new row needs no user.
			mExec(t, pool, `INSERT INTO billing_entitlements (tenant_id, plan) VALUES ($1, 'pro')`, team)
			mExec(t, pool, `DELETE FROM billing_entitlements WHERE tenant_id = $1`, team)

			// The Down part refuses a row that the old schema cannot hold, and changes nothing.
			columns := func() int64 {
				return mInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE column_name = 'tenant_id' AND table_name = ANY ($1)`, tables)
			}
			type step struct {
				sql  string
				args []any
			}
			refuse := func(setup, undo step) {
				t.Helper()
				mExec(t, pool, setup.sql, setup.args...)
				err := m.KitDown(ctx)
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("down after %q = %v, want an error with a Try line", setup.sql, err)
				}
				if columns() != 4 || pkey("billing_customers") != "tenant_id" {
					t.Fatalf("a refused down changed the schema: columns %d, primary key %q", columns(), pkey("billing_customers"))
				}
				mExec(t, pool, undo.sql, undo.args...)
			}
			refuse(step{`INSERT INTO billing_customers (tenant_id, customer_id) VALUES ($1, 'cus_team')`, []any{team}},
				step{`DELETE FROM billing_customers WHERE tenant_id = $1`, []any{team}})
			refuse(step{`INSERT INTO billing_subscriptions (id, tenant_id, user_id, customer_id, status) VALUES ('sub_team', $1, $2, 'cus_x', 'active')`, []any{team, other}},
				step{`DELETE FROM billing_subscriptions WHERE id = 'sub_team'`, nil})
			refuse(step{`UPDATE billing_entitlements SET user_id = NULL WHERE tenant_id = $1`, []any{payerTenant}},
				step{`UPDATE billing_entitlements SET user_id = $1 WHERE tenant_id = $2`, []any{payer, payerTenant}})
			refuse(step{`INSERT INTO billing_usage_reports (tenant_id, day, reported) VALUES ($1, '2026-11-08', 1)`, []any{otherTenant}},
				step{`DELETE FROM billing_usage_reports WHERE tenant_id = $1 AND day = '2026-11-08'`, []any{otherTenant}})

			if err := m.KitDown(ctx); err != nil {
				t.Fatalf("down: %v", err)
			}
			if n := columns(); n != 0 {
				t.Errorf("after down: %d tenant_id columns, want 0", n)
			}
			wantOld := map[string]string{"billing_customers": "user_id", "billing_subscriptions": "id", "billing_entitlements": "user_id", "billing_usage_reports": "user_id,day"}
			for _, table := range tables {
				if got := pkey(table); got != wantOld[table] {
					t.Errorf("after down: primary key of %s = %q, want %q", table, got, wantOld[table])
				}
				if nullable(table, "user_id") != "NO" || userKeys(table) != 1 {
					t.Errorf("after down: %s user_id nullable %q, foreign keys %d", table, nullable(table, "user_id"), userKeys(table))
				}
			}
			if n := mInt(t, pool, `SELECT count(*) FROM billing_usage_reports`); n != 2 {
				t.Errorf("usage reports after down = %d, want 2", n)
			}
			if withAudit {
				for table, args := range map[string]string{"billing_customers": "('user_id', 'user_id')", "billing_subscriptions": "('user_id', 'id')", "billing_entitlements": "('user_id', 'user_id')"} {
					if def := mTrigger(t, pool, table, table+"_audit"); !strings.Contains(def, "audit_row_change"+args) {
						t.Errorf("%s_audit after down = %q, want the old arguments %s", table, def, args)
					}
				}
				mExec(t, pool, `UPDATE billing_entitlements SET plan = 'free' WHERE user_id = $1`, payer)
			}
			if err := m.KitUp(ctx); err != nil {
				t.Fatalf("up again: %v", err)
			}
		})
	}
}

// usageTables are the four tables of the kit migration 00023 (ADR 0052 section 10.1).
var usageTables = []string{"billing_usage_keys", "billing_usage_totals", "billing_hook_events", "billing_checkout_sessions"}

// TestMigrationBillingUsage checks the kit migration 00023: no table has a
// trigger, a write adds no audit event, and a delete of a tenant deletes its rows
// (ADR 0052 section 10.1, finding 4 of the review).
func TestMigrationBillingUsage(t *testing.T) {
	pool := billingDB(t, true)
	if _, ok := packsql.Kit(t, "billing")["00023_billing_usage.sql"]; !ok {
		t.Fatal("the billing pack has no kit migration 00023_billing_usage.sql")
	}
	for _, table := range usageTables {
		if n := mInt(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass($1) AND NOT tgisinternal`, table); n != 0 {
			t.Errorf("%s has %d triggers, want 0", table, n)
		}
	}
	// The audit module is in the database: the tables of ADR 0032 have their triggers.
	if mTrigger(t, pool, "billing_customers", "billing_customers_audit") == "" {
		t.Fatal("the audit trigger of billing_customers is missing, so the database has no audit module")
	}
	tenants := [2]int64{}
	for i, name := range []string{"Tenant A", "Tenant B"} {
		tenants[i] = mInt(t, pool, `INSERT INTO tenants (name) VALUES ($1) RETURNING id`, name)
	}
	before := mInt(t, pool, `SELECT count(*) FROM audit_events`)
	for _, tenant := range tenants {
		mExec(t, pool, `INSERT INTO billing_usage_keys (tenant_id, meter, key, quantity, billable, used_at) VALUES ($1, 'report_pages', 'work:1', 3, true, now())`, tenant)
		mExec(t, pool, `INSERT INTO billing_usage_totals (tenant_id, meter, total) VALUES ($1, 'report_pages', 3)`, tenant)
		mExec(t, pool, `INSERT INTO billing_hook_events (event_id, type, tenant_id, created_at, api_version, object) VALUES ('evt_' || $1::bigint, 'invoice.paid', $1::bigint, now(), '2026-10-28.endive', '{}')`, tenant)
		mExec(t, pool, `INSERT INTO billing_checkout_sessions (tenant_id, attempt, request_digest, session_id, expires_at) VALUES ($1, 1, 'digest', 'cs_test_1', now())`, tenant)
	}
	mExec(t, pool, `UPDATE billing_usage_totals SET pending = 3, reported = 3`)
	mExec(t, pool, `UPDATE billing_checkout_sessions SET setup_paid_at = now(), setup_paid_session = 'cs_test_1'`)
	mExec(t, pool, `UPDATE billing_hook_events SET object = NULL, delivered_at = now()`)
	mExec(t, pool, `DELETE FROM billing_usage_keys WHERE tenant_id = $1`, tenants[1])
	if after := mInt(t, pool, `SELECT count(*) FROM audit_events`); after != before {
		t.Errorf("the writes added %d audit events, want 0", after-before)
	}
	mExec(t, pool, `DELETE FROM tenants WHERE id = $1`, tenants[0])
	for _, table := range usageTables {
		if n := mInt(t, pool, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, tenants[0]); n != 0 {
			t.Errorf("%s keeps %d rows of a deleted tenant", table, n)
		}
	}
	if n := mInt(t, pool, `SELECT count(*) FROM billing_checkout_sessions WHERE tenant_id = $1`, tenants[1]); n != 1 {
		t.Errorf("the delete of one tenant removed the row of the other tenant")
	}
	// The table of the sessions has no column for a URL (section 8.6).
	if n := mInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'billing_checkout_sessions' AND column_name LIKE '%url%'`); n != 0 {
		t.Error("billing_checkout_sessions has a URL column")
	}
}
