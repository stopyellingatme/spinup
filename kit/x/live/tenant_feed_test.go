package live

import (
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestFeedTenantIndexMigration(t *testing.T) {
	kit := packsql.Kit(t, "live")
	var found bool
	for name, file := range kit {
		if name < "00028" {
			continue
		}
		up, down, ok := strings.Cut(string(file.Data), "-- +goose Down")
		if !strings.Contains(up, "live_feeds_tenant_idx") {
			continue
		}
		found = true
		if !ok || !strings.Contains(up, "-- +goose NO TRANSACTION") ||
			!strings.Contains(up, "CREATE INDEX CONCURRENTLY IF NOT EXISTS live_feeds_tenant_idx") ||
			!strings.Contains(down, "DROP INDEX CONCURRENTLY IF EXISTS live_feeds_tenant_idx") {
			t.Errorf("%s must create and drop the tenant index concurrently outside a transaction", name)
		}
	}
	if !found {
		t.Fatal("missing tenant index migration")
	}
}

func TestFeedTenantMigration(t *testing.T) {
	kit := packsql.Kit(t, "auth", "live")
	if _, ok := kit["00028_live_feed_tenant.sql"]; !ok {
		t.Fatal("missing migration 00028")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00028")))
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'live_feeds' AND column_name = 'tenant_id' AND data_type = 'bigint' AND is_nullable = 'YES'`,
		`SELECT count(*) FROM pg_constraint WHERE conrelid = 'live_feeds'::regclass AND confrelid = 'tenants'::regclass AND confdeltype = 'c' AND pg_get_constraintdef(oid) LIKE 'FOREIGN KEY (tenant_id)%'`,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'live_feeds' AND indexname = 'live_feeds_tenant_idx' AND indexdef LIKE '%(tenant_id)%WHERE (tenant_id IS NOT NULL)%'`,
	} {
		if got := count(t, pool, query); got != 1 {
			t.Errorf("schema check = %d, want 1: %s", got, query)
		}
	}
	if err := m.KitDownTo(t.Context(), 16); err != nil {
		t.Fatal(err)
	}
	if got := count(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'live_feeds' AND column_name = 'tenant_id'`); got != 0 {
		t.Fatalf("column remains after down: %d", got)
	}
}

func TestTenantFeedPublishAndRemoval(t *testing.T) {
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "live")))
	exec(t, pool, `INSERT INTO users (id, email, password_hash) OVERRIDING SYSTEM VALUE VALUES (41, 'user@example.com', 'fake')`)
	exec(t, pool, `INSERT INTO tenants (id, name) OVERRIDING SYSTEM VALUE VALUES (41, 'first'), (42, 'second')`)
	kept := testkit.SnapshotTenant(t, pool, 42)
	tenant := TenantKey("tenant_feed", 41)
	user := OwnedKey("user_feed", 41)
	shared := SharedKey("shared_feed")
	for _, key := range []Key{tenant, user, shared} {
		publish(t, pool, key, Touch("1"))
	}
	check := func(key Key, want *int64) {
		t.Helper()
		var got *int64
		if err := pool.QueryRow(t.Context(), `SELECT tenant_id FROM live_feeds WHERE key = $1`, string(key)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("tenant_id for %s = %v, want %v", key, got, want)
		}
	}
	id := int64(41)
	check(tenant, &id)
	check(user, nil)
	check(shared, nil)
	exec(t, pool, `UPDATE live_feeds SET tenant_id = NULL WHERE key = $1`, string(tenant))
	publish(t, pool, tenant, Touch("2"))
	check(tenant, &id)
	exec(t, pool, `DELETE FROM tenants WHERE id = 41`)
	testkit.AssertTenantRemoved(t, pool, 41, kept)
	for _, key := range []Key{tenant, user, shared} {
		var feeds, patches int
		if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM live_feeds WHERE key = $1), (SELECT count(*) FROM live_outbox WHERE feed = $1)`, string(key)).Scan(&feeds, &patches); err != nil {
			t.Fatal(err)
		}
		want := 1
		if key == tenant {
			want = 0
		}
		if feeds != want || patches != want {
			t.Errorf("%s: feeds %d, patches %d, want %d each", key, feeds, patches, want)
		}
	}
}
