package audit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
)

func TestTenantPruneAndExport(t *testing.T) {
	pool, url := schemaDB(t)
	fsys := tenantShape(t, true)
	fsys["00026_audit_tenant_prune.sql"] = packFile(t, "audit", "00026_audit_tenant_prune.sql")
	migrate(t, url, fsys, -1)
	ctx := context.Background()
	exec(t, pool, `CREATE TABLE samples (id bigint PRIMARY KEY, tenant_id bigint, value text); CREATE TRIGGER samples_audit AFTER INSERT OR UPDATE OR DELETE ON samples FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id')`)
	exec(t, pool, `INSERT INTO samples VALUES (1, 101, 'a'), (2, 102, 'b')`)
	err := audit.InTx(audit.WithActor(ctx, audit.Actor{Kind: audit.KindSystem, Source: audit.SourceJob}), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SET LOCAL spinup.audit_values = 'off'; UPDATE samples SET value = 'c' WHERE id = 1; DELETE FROM samples WHERE id = 1`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT action, table_name, record_id, tenant_id, actor_kind, changes::text FROM audit_events WHERE table_name = 'samples' AND record_id = '1' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for rows.Next() {
		var action, table, key, actor, changes string
		var tenant int64
		if err := rows.Scan(&action, &table, &key, &tenant, &actor, &changes); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
		if table != "samples" || key != "1" || tenant != 101 {
			t.Fatal(table, key, tenant)
		}
		if action != "create" && (changes != "{}" || actor != "system") {
			t.Fatal(action, changes, actor)
		}
		if action == "create" && changes == "{}" {
			t.Fatal("create lost values")
		}
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	rows.Close()
	if strings.Join(actions, ",") != "create,update,delete" {
		t.Fatal(actions)
	}
	var out bytes.Buffer
	count, err := audit.ExportTenant(ctx, pool, 101, &out)
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
	var previous int64
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var e audit.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.TenantID != 101 || e.ID <= previous {
			t.Fatal(e)
		}
		previous = e.ID
	}
	if _, err := audit.PruneTenant(ctx, pool, 101, " "); err == nil {
		t.Fatal("empty reason accepted")
	}
	exec(t, pool, `INSERT INTO tenants (id, name) OVERRIDING SYSTEM VALUE VALUES (103, 'Sample')`)
	if _, err := audit.PruneTenant(ctx, pool, 103, "remove"); err == nil {
		t.Fatal("existing tenant accepted")
	}
	count, err = audit.PruneTenant(ctx, pool, 101, "remove")
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
	if n := queryInt64(t, pool, `SELECT count(*) FROM audit_events WHERE tenant_id = 101`); n != 0 {
		t.Fatal(n)
	}
	if n := queryInt64(t, pool, `SELECT count(*) FROM audit_events WHERE tenant_id = 102`); n != 1 {
		t.Fatal(n)
	}
	if n := queryInt64(t, pool, `SELECT count(*) FROM audit_events WHERE action = 'audit.prune_tenant' AND tenant_id IS NULL AND record_id = '101' AND changes->>'count' = '3'`); n != 1 {
		t.Fatal(n)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM audit_events`); err == nil {
		t.Fatal("direct delete accepted")
	}
	migrate(t, url, fsys, 13)
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regprocedure('audit_prune_tenant(bigint,text)') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatal(exists, err)
	}
	exec(t, pool, `BEGIN; SET LOCAL spinup.audit_values = 'off'; UPDATE samples SET value = 'd' WHERE id = 2; COMMIT`)
	if n := queryInt64(t, pool, `SELECT count(*) FROM audit_events WHERE table_name = 'samples' AND action = 'update' AND changes <> '{}'::jsonb`); n != 1 {
		t.Fatal(n)
	}
}

func TestTenantMigrationBody(t *testing.T) {
	original := string(packFile(t, "audit", "00013_audit_tenant.sql").Data)
	migration := string(packFile(t, "audit", "00026_audit_tenant_prune.sql").Data)
	extract := func(s string) string {
		start := strings.Index(s, "CREATE OR REPLACE FUNCTION audit_row_change()")
		if start < 0 {
			t.Fatal("missing function")
		}
		s = s[start:]
		end := strings.Index(s, "-- +goose StatementEnd")
		if end < 0 {
			t.Fatal("missing end")
		}
		return s[:end]
	}
	rule := "    IF current_setting('spinup.audit_values', true) = 'off' THEN\n        diff := '{}'::jsonb;\n    END IF;\n\n"
	parts := strings.SplitN(migration, "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("missing down")
	}
	if strings.Replace(extract(parts[0]), rule, "", 1) != extract(original) || extract(parts[1]) != extract(original) {
		t.Fatal("row function differs from migration 00013")
	}
}
