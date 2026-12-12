package testkit_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestTenantRows(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to run the tenant rows test")
	}
	for _, tc := range []struct{ name, change, want string }{
		{"removed", "", ""},
		{"tenant row", `INSERT INTO alpha VALUES (1, 1, 'left')`, "alpha"},
		{"kept row", `UPDATE beta SET value = 'changed' WHERE tenant_id = 2`, "beta"},
		{"river metadata", `INSERT INTO river_job VALUES (3, 'work', 'available', '{"tenant_id":1}', '{}')`, "river_job"},
		{"river argument", `INSERT INTO river_job VALUES (3, 'work', 'available', '{}', '{"tenant_id":1}')`, "river_job"},
		{"removal job", `INSERT INTO river_job VALUES (3, 'tenants.remove', 'completed', '{"tenant_id":1}', '{"tenant_id":1}')`, ""},
		{"queued removal job", `INSERT INTO river_job VALUES (3, 'tenants.remove', 'available', '{"tenant_id":1}', '{"tenant_id":1}')`, "river_job"},
		{"second removal job", `INSERT INTO river_job VALUES (3, 'tenants.remove', 'completed', '{"tenant_id":1}', '{"tenant_id":1}'), (4, 'tenants.remove', 'running', '{"tenant_id":1}', '{"tenant_id":1}')`, "river_job"},
		{"kept removal job", `INSERT INTO river_job VALUES (3, 'tenants.remove', 'completed', '{"tenant_id":2}', '{"tenant_id":2}')`, "river_job"},
		{"new table", `CREATE TABLE later (tenant_id bigint, value text); INSERT INTO later VALUES (1, 'left')`, "later"},
		{"tenant exists", `INSERT INTO tenants VALUES (1)`, "tenants"},
		{"kept river", `UPDATE river_job SET args = '{"tenant_id":2,"value":"changed"}' WHERE id = 2`, "river_job"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testkit.DB(t)
			sql := `CREATE TABLE tenants (id bigint PRIMARY KEY);
CREATE TABLE alpha (id bigint, tenant_id bigint, value text);
CREATE TABLE beta (id bigint, tenant_id bigint, value text);
CREATE TABLE gamma (id bigint, tenant_id bigint, value text);
CREATE TABLE river_job (id bigint, kind text, state text, metadata jsonb, args jsonb);
INSERT INTO tenants VALUES (1), (2);
INSERT INTO alpha VALUES (1,1,'a'), (2,2,'b');
INSERT INTO beta VALUES (1,1,'a'), (2,2,'b');
INSERT INTO gamma VALUES (1,1,'a'), (2,2,'b');
INSERT INTO river_job VALUES (1,'work','available','{"tenant_id":1}','{}'), (2,'work','available','{}','{"tenant_id":2}');`
			if _, err := pool.Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
			kept := testkit.SnapshotTenant(t, pool, 2)
			if _, err := pool.Exec(t.Context(), `DELETE FROM alpha WHERE tenant_id=1; DELETE FROM beta WHERE tenant_id=1; DELETE FROM gamma WHERE tenant_id=1; DELETE FROM river_job WHERE id=1; DELETE FROM tenants WHERE id=1;`+tc.change); err != nil {
				t.Fatal(err)
			}
			rec := &recorder{TB: t}
			testkit.AssertTenantRemoved(rec, pool, 1, kept)
			if tc.want == "" && len(rec.errors) != 0 {
				t.Fatalf("unexpected failures: %v", rec.errors)
			}
			if tc.want != "" {
				joined := strings.Join(rec.errors, "\n")
				for _, part := range []string{tc.want, "1", "Try:"} {
					if !strings.Contains(joined, part) {
						t.Errorf("failure %q lacks %q", joined, part)
					}
				}
			}
		})
	}
}
