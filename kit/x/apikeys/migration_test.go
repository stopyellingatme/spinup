package apikeys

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

func sqlExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func sqlInt(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func sqlText(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// triggerDef returns the definition of the trigger, or an empty string.
func triggerDef(t *testing.T, pool *pgxpool.Pool, table, name string) string {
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

// usageShape describes the columns and constraints of api_key_usage.
const usageShape = `SELECT (SELECT string_agg(column_name || ':' || data_type || ':' || is_nullable, ',' ORDER BY ordinal_position)
    FROM information_schema.columns WHERE table_name = 'api_key_usage')
  || '|' || (SELECT string_agg(pg_get_constraintdef(oid), ',' ORDER BY conname) FROM pg_constraint WHERE conrelid = 'api_key_usage'::regclass)`

// TestMigrationAPIKeysTenant applies kit migration 00014 to keys and plans of the
// schema before it (ADR 0043 sections 3.3, 3.6, and 9.1).
func TestMigrationAPIKeysTenant(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	for _, withAudit := range []bool{false, true} {
		t.Run(map[bool]string{false: "apikeys", true: "apikeys and audit"}[withAudit], func(t *testing.T) {
			t.Parallel()
			packs := []string{"auth", "apikeys"}
			if withAudit {
				packs = append(packs, "audit")
			}
			kit := packsql.Kit(t, packs...)
			// Each KitDown below runs the Down part of 00014, so the kit stops before
			// kit migration 00018 of the auth pack.
			delete(kit, "00018_invitations.sql")
			if _, ok := kit["00014_api_keys_tenant.sql"]; !ok {
				t.Fatal("the apikeys pack has no kit migration 00014_api_keys_tenant.sql")
			}
			pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00014")))
			ctx := t.Context()

			// The users of the schema before the move: each one has a personal tenant,
			// as kit auth makes it. A team tenant moves the tenant IDs past the user IDs.
			team := sqlInt(t, pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
			sqlExec(t, pool, `SELECT setval(pg_get_serial_sequence('tenants', 'id'), $1 + 100)`, team)
			user := func(email, role string) (int64, int64) {
				t.Helper()
				id := sqlInt(t, pool, `INSERT INTO users (email, password_hash, role) VALUES ($1, 'unused', $2) RETURNING id`, email, role)
				tenant := sqlInt(t, pool, `INSERT INTO tenants (name, personal_user_id) VALUES ($1, $2) RETURNING id`, email, id)
				sqlExec(t, pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, '')`, tenant, id)
				return id, tenant
			}
			maker, makerTenant := user("maker@example.com", "manager")
			other, otherTenant := user("other@example.com", "staff")
			key := func(userID int64, name string) int64 {
				t.Helper()
				return sqlInt(t, pool, `INSERT INTO api_keys (user_id, name, scope, token_hash, display) VALUES ($1, $2, 'read', decode(md5($2), 'hex'), 'key_x') RETURNING id`, userID, name)
			}
			first, second := key(maker, "first"), key(maker, "second")
			third := key(other, "third")
			sqlExec(t, pool, `INSERT INTO api_key_plans (user_id, plan) VALUES ($1, 'pro')`, maker)
			sqlExec(t, pool, `INSERT INTO api_key_usage (key_id, day, count) VALUES ($1, current_date, 3)`, first)
			shape := sqlText(t, pool, usageShape)
			var events int64
			if withAudit {
				events = sqlInt(t, pool, `SELECT count(*) FROM audit_events`)
			}

			m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			if err := m.KitUp(ctx); err != nil {
				t.Fatalf("up: %v", err)
			}

			for _, k := range []struct {
				id, tenant int64
				role       string
			}{{first, makerTenant, "manager"}, {second, makerTenant, "manager"}, {third, otherTenant, "staff"}} {
				var tenant int64
				var role string
				if err := pool.QueryRow(ctx, `SELECT tenant_id, role FROM api_keys WHERE id = $1`, k.id).Scan(&tenant, &role); err != nil {
					t.Fatal(err)
				}
				if tenant != k.tenant || role != k.role {
					t.Errorf("key %d: tenant %d role %q, want %d and %q", k.id, tenant, role, k.tenant, k.role)
				}
			}
			if got := sqlInt(t, pool, `SELECT tenant_id FROM api_key_plans WHERE user_id = $1`, maker); got != makerTenant {
				t.Errorf("plan tenant = %d, want %d", got, makerTenant)
			}
			pkey := func() string {
				return sqlText(t, pool, `SELECT string_agg(a.attname, ',') FROM pg_index AS i
    JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
    WHERE i.indrelid = 'api_key_plans'::regclass AND i.indisprimary`)
			}
			if got := pkey(); got != "tenant_id" {
				t.Errorf("primary key of api_key_plans = %q, want tenant_id", got)
			}
			nullable := func(table, column string) string {
				return sqlText(t, pool, `SELECT is_nullable FROM information_schema.columns WHERE table_name = $1 AND column_name = $2`, table, column)
			}
			if nullable("api_key_plans", "user_id") != "YES" || nullable("api_keys", "tenant_id") != "NO" {
				t.Errorf("api_key_plans.user_id nullable %q, api_keys.tenant_id nullable %q", nullable("api_key_plans", "user_id"), nullable("api_keys", "tenant_id"))
			}
			userKeys := func() int64 {
				return sqlInt(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'api_key_plans'::regclass AND contype = 'f' AND confrelid = 'users'::regclass`)
			}
			if n := userKeys(); n != 0 {
				t.Errorf("api_key_plans has %d foreign keys to users, want 0", n)
			}
			if got := sqlText(t, pool, usageShape); got != shape {
				t.Errorf("api_key_usage changed:\n%s\nwant:\n%s", got, shape)
			}
			if withAudit {
				if n := sqlInt(t, pool, `SELECT count(*) FROM audit_events`); n != events {
					t.Errorf("audit events after the backfill = %d, want %d", n, events)
				}
				if def := triggerDef(t, pool, "api_key_plans", "api_key_plans_audit"); !strings.Contains(def, "audit_row_change('', 'tenant_id')") {
					t.Errorf("api_key_plans_audit = %q, want the arguments ('', 'tenant_id')", def)
				}
				if def := triggerDef(t, pool, "api_keys", "api_keys_audit"); !strings.Contains(def, "audit_row_change('user_id', 'id', 'token_hash')") {
					t.Errorf("api_keys_audit = %q, want the old arguments", def)
				}
				for _, name := range []string{"api_keys_audit_truncate", "api_key_plans_audit_truncate"} {
					table, _, _ := strings.Cut(name, "_audit")
					if triggerDef(t, pool, table, name) == "" {
						t.Errorf("the trigger %s is missing", name)
					}
				}
				// A write after the move records the tenant of the row.
				sqlExec(t, pool, `UPDATE api_key_plans SET plan = 'free' WHERE tenant_id = $1`, makerTenant)
				if got := sqlInt(t, pool, `SELECT tenant_id FROM audit_events WHERE table_name = 'api_key_plans' ORDER BY id DESC LIMIT 1`); got != makerTenant {
					t.Errorf("audit tenant of the plan change = %d, want %d", got, makerTenant)
				}
			} else if triggerDef(t, pool, "api_key_plans", "api_key_plans_audit") != "" {
				t.Error("the plan trigger exists without the audit module")
			}

			// The Down part refuses a row that the old schema cannot hold, and changes nothing.
			columns := func() int64 {
				return sqlInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE (table_name, column_name) IN (('api_keys', 'tenant_id'), ('api_keys', 'role'), ('api_key_plans', 'tenant_id'))`)
			}
			type step struct {
				sql  string
				args []any
			}
			refuse := func(setup, undo step) {
				t.Helper()
				sqlExec(t, pool, setup.sql, setup.args...)
				err := m.KitDown(ctx)
				if err == nil || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("down after %q = %v, want an error with a Try line", setup.sql, err)
				}
				if columns() != 3 || pkey() != "tenant_id" {
					t.Fatalf("a refused down changed the schema: columns %d, primary key %q", columns(), pkey())
				}
				sqlExec(t, pool, undo.sql, undo.args...)
			}
			refuse(step{`UPDATE api_key_plans SET user_id = NULL WHERE user_id = $1`, []any{maker}},
				step{`UPDATE api_key_plans SET user_id = $1 WHERE tenant_id = $2`, []any{maker, makerTenant}})
			refuse(step{`INSERT INTO api_key_plans (tenant_id, user_id, plan) VALUES ($1, $2, 'free')`, []any{team, other}},
				step{`DELETE FROM api_key_plans WHERE tenant_id = $1`, []any{team}})
			refuse(step{`UPDATE api_keys SET tenant_id = $1 WHERE id = $2`, []any{team, third}},
				step{`UPDATE api_keys SET tenant_id = $1 WHERE id = $2`, []any{otherTenant, third}})

			if err := m.KitDown(ctx); err != nil {
				t.Fatalf("down: %v", err)
			}
			if columns() != 0 || pkey() != "user_id" || nullable("api_key_plans", "user_id") != "NO" || userKeys() != 1 {
				t.Errorf("after down: columns %d, primary key %q, user_id nullable %q, foreign keys %d", columns(), pkey(), nullable("api_key_plans", "user_id"), userKeys())
			}
			if n := sqlInt(t, pool, `SELECT count(*) FROM api_keys`); n != 3 {
				t.Errorf("keys after down = %d, want 3", n)
			}
			if withAudit {
				if def := triggerDef(t, pool, "api_key_plans", "api_key_plans_audit"); !strings.Contains(def, "audit_row_change('user_id', 'user_id')") {
					t.Errorf("api_key_plans_audit after down = %q, want the old arguments", def)
				}
				sqlExec(t, pool, `UPDATE api_key_plans SET plan = 'pro' WHERE user_id = $1`, maker)
			}
		})
	}
}
