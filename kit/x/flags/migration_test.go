package flags

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func migText(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// migTrigger returns the definition of the trigger, or an empty string.
func migTrigger(t *testing.T, pool *pgxpool.Pool, table, name string) string {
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

// tableShape describes the columns, the constraints, and the triggers of a table.
const tableShape = `SELECT coalesce((SELECT string_agg(column_name || ':' || data_type || ':' || is_nullable || ':' || coalesce(column_default, ''), ',' ORDER BY ordinal_position)
    FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1), '')
  || '|' || coalesce((SELECT string_agg(pg_get_constraintdef(oid), ',' ORDER BY conname) FROM pg_constraint WHERE conrelid = to_regclass($1) AND contype <> 'n'), '')
  || '|' || coalesce((SELECT string_agg(pg_get_triggerdef(oid), ',' ORDER BY tgname) FROM pg_trigger WHERE tgrelid = to_regclass($1) AND NOT tgisinternal), '')`

// TestMigrationFlagsTenant applies kit migration 00015 to the schema before it
// (ADR 0043 sections 3.3, 3.4, 3.7, and 10.2).
func TestMigrationFlagsTenant(t *testing.T) {
	requireStoreDB(t)
	for _, withAudit := range []bool{false, true} {
		t.Run(map[bool]string{false: "flags", true: "flags and audit"}[withAudit], func(t *testing.T) {
			t.Parallel()
			kit := flagMigrations(t, withAudit)
			// Each KitDown below runs the Down part of 00015, so the kit stops before
			// kit migration 00018 of the auth pack.
			delete(kit, "00018_invitations.sql")
			source, ok := kit["00015_flags_tenant.sql"]
			if !ok {
				t.Fatal("the flags pack has no kit migration 00015_flags_tenant.sql")
			}
			text := string(source.Data)
			for _, want := range []string{
				"-- spinup:safe",
				`SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`,
				"to_regprocedure('public.audit_row_change()')",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("00015_flags_tenant.sql lacks %q", want)
				}
			}
			up, _, _ := strings.Cut(text, "-- +goose Down")
			if first := firstStatement(up); !strings.HasPrefix(first, "SELECT set_config('spinup.audit'") {
				t.Errorf("the first statement of 00015 is %q, want the audit actor", first)
			}
			pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00015")))
			ctx := t.Context()
			users := migText(t, pool, tableShape, "feature_flag_users")
			flags := migText(t, pool, tableShape, "feature_flags")

			m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			if err := m.KitUp(ctx); err != nil {
				t.Fatalf("up: %v", err)
			}

			if got := migText(t, pool, `SELECT data_type || ':' || is_nullable || ':' || column_default FROM information_schema.columns WHERE table_name = 'feature_flags' AND column_name = 'operators'`); got != "boolean:NO:false" {
				t.Errorf("feature_flags.operators = %q, want boolean:NO:false", got)
			}
			const tenantsShape = "flag_key:text:NO:,tenant_id:bigint:NO:,enabled:boolean:NO:,updated_at:timestamp with time zone:NO:now()|" +
				"FOREIGN KEY (flag_key) REFERENCES feature_flags(key) ON DELETE CASCADE,PRIMARY KEY (flag_key, tenant_id),FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE|"
			got := migText(t, pool, tableShape, "feature_flag_tenants")
			shape, triggers, _ := strings.Cut(got, "|")
			constraints, triggers, _ := strings.Cut(triggers, "|")
			if shape+"|"+constraints+"|" != tenantsShape {
				t.Errorf("feature_flag_tenants = %q, want %q", shape+"|"+constraints+"|", tenantsShape)
			}
			if got := migText(t, pool, tableShape, "feature_flag_users"); got != users {
				t.Errorf("feature_flag_users changed:\n%s\nwant:\n%s", got, users)
			}

			if withAudit {
				if def := migTrigger(t, pool, "feature_flag_tenants", "feature_flag_tenants_audit"); !strings.Contains(def, "AFTER INSERT OR DELETE OR UPDATE") || !strings.Contains(def, "audit_row_change('', 'flag_key,tenant_id')") {
					t.Errorf("feature_flag_tenants_audit = %q, want the arguments ('', 'flag_key,tenant_id')", def)
				}
				if def := migTrigger(t, pool, "feature_flag_tenants", "feature_flag_tenants_audit_truncate"); !strings.Contains(def, "audit_truncate()") {
					t.Errorf("feature_flag_tenants_audit_truncate = %q", def)
				}
				// A write records the tenant of the row and the composite record ID.
				tenant := sqlTenant(t, pool, "Tenant A")
				storeExec(t, pool, `INSERT INTO feature_flags (key) VALUES ('new_checkout')`)
				if _, err := pool.Exec(ctx, `INSERT INTO feature_flag_tenants (flag_key, tenant_id, enabled) VALUES ('new_checkout', $1, true)`, tenant); err != nil {
					t.Fatal(err)
				}
				var record string
				var eventTenant int64
				if err := pool.QueryRow(ctx, `SELECT record_id, coalesce(tenant_id, 0) FROM audit_events WHERE table_name = 'feature_flag_tenants' ORDER BY id DESC LIMIT 1`).Scan(&record, &eventTenant); err != nil {
					t.Fatal(err)
				}
				if want := "new_checkout:" + strconv.FormatInt(tenant, 10); record != want || eventTenant != tenant {
					t.Errorf("audit event = record %q tenant %d, want %q and %d", record, eventTenant, want, tenant)
				}
				storeExec(t, pool, `DELETE FROM feature_flag_tenants`)
				storeExec(t, pool, `DELETE FROM feature_flags`)
			} else if triggers != "" {
				t.Errorf("feature_flag_tenants has triggers without the audit module: %s", triggers)
			}

			if err := m.KitDown(ctx); err != nil {
				t.Fatalf("down: %v", err)
			}
			if got := migText(t, pool, `SELECT coalesce(to_regclass('public.feature_flag_tenants')::text, '')`); got != "" {
				t.Errorf("feature_flag_tenants exists after down")
			}
			if got := migText(t, pool, tableShape, "feature_flags"); got != flags {
				t.Errorf("feature_flags after down:\n%s\nwant:\n%s", got, flags)
			}
			if got := migText(t, pool, tableShape, "feature_flag_users"); got != users {
				t.Errorf("feature_flag_users after down:\n%s\nwant:\n%s", got, users)
			}
		})
	}
}

// firstStatement returns the first SQL statement of an Up part, with no comment line.
func firstStatement(up string) string {
	for line := range strings.SplitSeq(up, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		return line
	}
	return ""
}

func sqlTenant(t *testing.T, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO tenants (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
