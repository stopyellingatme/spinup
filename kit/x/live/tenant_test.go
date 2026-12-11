package live_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/live"
	"github.com/stopyellingatme/spinup/kit/x/live/livetest"
)

// tenantMigration is the kit migration of ADR 0043 section 11.2.
const tenantMigration = "00016_live_tenant.sql"

// tenant returns a KeyFunc that gives the feed of the active tenant of the user,
// as the generated feeds do (ADR 0043 section 11.1).
func tenant(feed string) live.KeyFunc {
	return func(r *http.Request) (live.Key, error) {
		user, ok := auth.UserFrom(r.Context())
		if !ok || user.TenantID == 0 {
			return "", live.ErrUnauthorized
		}
		return live.TenantKey(feed, user.TenantID), nil
	}
}

// beforeTenantDB returns a pool on a new database with the kit migrations of
// the live pack before 00016, and a migrator that applies the rest.
func beforeTenantDB(t *testing.T) (*pgxpool.Pool, *db.Migrator) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	kit := packsql.Kit(t, "auth", "live")
	if _, ok := kit[tenantMigration]; !ok {
		t.Fatalf("the live pack has no kit migration %s", tenantMigration)
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00016")))
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return pool, m
}

func liveCount(t *testing.T, pool *pgxpool.Pool, sql string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// TestMigrationLiveTenantText checks the markers of the migration (ADR 0043
// sections 3.7 and 11.2).
func TestMigrationLiveTenantText(t *testing.T) {
	t.Parallel()
	kit := packsql.Kit(t, "live")
	file, ok := kit[tenantMigration]
	if !ok {
		t.Fatalf("the live pack has no kit migration %s", tenantMigration)
	}
	text := string(file.Data)
	up, down, ok := strings.Cut(text, "-- +goose Down")
	if !ok {
		t.Fatalf("%s has no Down part", tenantMigration)
	}
	var statements []string
	for line := range strings.SplitSeq(up, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "--") {
			statements = append(statements, line)
		}
	}
	want := []string{
		`SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`,
		`DELETE FROM live_feeds WHERE key ~ ':[0-9]+$';`,
	}
	if fmt.Sprint(statements) != fmt.Sprint(want) {
		t.Errorf("the Up part of %s has the statements %q, want %q", tenantMigration, statements, want)
	}
	if !strings.Contains(up, "-- spinup:allow-destructive ") {
		t.Errorf("the Up part of %s has no allow-destructive marker with a reason", tenantMigration)
	}
	for line := range strings.SplitSeq(down, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
			t.Errorf("the Down part of %s has the statement %q, want none", tenantMigration, line)
		}
	}
	if !strings.Contains(down, "cannot come back") {
		t.Errorf("the Down part of %s does not say why it does nothing", tenantMigration)
	}
}

// TestMigrationLiveTenant applies 00016 to feeds of the old user scope: it
// removes each scoped feed and its patches, and keeps the shared feed.
func TestMigrationLiveTenant(t *testing.T) {
	t.Parallel()
	pool, m := beforeTenantDB(t)
	if _, err := pool.Exec(t.Context(), `INSERT INTO live_feeds (key, seq) VALUES ('notes', 1), ('notes:5', 1), ('tasks:12', 1);
INSERT INTO live_outbox (feed, seq, changes) VALUES ('notes', 1, '[]'), ('notes:5', 1, '[]'), ('tasks:12', 1, '[]')`); err != nil {
		t.Fatal(err)
	}
	if got := liveCount(t, pool, `SELECT count(*) FROM live_outbox`); got != 3 {
		t.Fatalf("before the migration: %d outbox rows, want 3", got)
	}
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatalf("up: %v", err)
	}
	var keys []string
	rows, err := pool.Query(t.Context(), `SELECT key FROM live_feeds ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys) != "[notes]" {
		t.Fatalf("live_feeds after the migration = %v, want [notes]", keys)
	}
	if got := liveCount(t, pool, `SELECT count(*) FROM live_outbox WHERE feed IN ('notes:5', 'tasks:12')`); got != 0 {
		t.Fatalf("live_outbox holds %d rows of the removed feeds, want 0", got)
	}
	if got := liveCount(t, pool, `SELECT count(*) FROM live_outbox WHERE feed = 'notes'`); got != 1 {
		t.Fatalf("live_outbox holds %d rows of the shared feed, want 1", got)
	}
	// The Down part does nothing: the feed rows stay as they are.
	if err := m.KitDownTo(t.Context(), 11); err != nil {
		t.Fatalf("down: %v", err)
	}
	if got := liveCount(t, pool, `SELECT count(*) FROM live_feeds`); got != 1 {
		t.Fatalf("after down: %d feeds, want 1", got)
	}
}

// TestMigrationLiveTenantReset checks that a feed that the migration removed
// starts again with a larger epoch, so a client with an old cursor gets a
// sync and loads a new snapshot (ADR 0033 section 8, ADR 0043 section 11.2).
func TestMigrationLiveTenantReset(t *testing.T) {
	t.Parallel()
	pool, m := beforeTenantDB(t)
	key := live.TenantKey("tenant_scope", 5)
	if _, err := pool.Exec(t.Context(), `INSERT INTO live_feeds (key, seq) VALUES ($1, 2)`, string(key)); err != nil {
		t.Fatal(err)
	}
	var old live.Cursor
	if err := pool.QueryRow(t.Context(), `SELECT epoch, seq FROM live_feeds WHERE key = $1`, string(key)).Scan(&old.Epoch, &old.Seq); err != nil {
		t.Fatal(err)
	}
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO tenants (id, name) OVERRIDING SYSTEM VALUE VALUES (5, 'first')`); err != nil {
		t.Fatal(err)
	}
	// The epoch has a resolution of one millisecond.
	time.Sleep(5 * time.Millisecond)
	publishTx(t, pool, key, live.Touch("3"))
	var epoch, seq int64
	if err := pool.QueryRow(t.Context(), `SELECT epoch, seq FROM live_feeds WHERE key = $1`, string(key)).Scan(&epoch, &seq); err != nil {
		t.Fatal(err)
	}
	if epoch <= old.Epoch || seq != 1 {
		t.Fatalf("the new feed has the cursor %d-%d, want an epoch larger than %d and seq 1", epoch, seq, old.Epoch)
	}

	h := livetest.Hub(t, pool, live.WithHeartbeat(time.Hour))
	user := livetest.WithUser(auth.User{ID: 9, TenantID: 5})
	s := livetest.Open(t, h.Stream(tenant("tenant_scope")), fmt.Sprintf("/api/live/tenant_scope/live?since=%d-%d", old.Epoch, old.Seq), user)
	if _, p := next(t, s, "sync"); p.Reason != "epoch" || p.Epoch != epoch || p.Seq != 1 {
		t.Fatalf("sync %+v, want the reason epoch and the cursor %d-1", p, epoch)
	}
	end(t, s)

	snapshot := live.Snapshot(h, tenant("tenant_scope"), func(context.Context, live.Key, int) ([]int, error) { return []int{}, nil })
	rec := get(snapshot, "/api/live/tenant_scope", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot status %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Epoch int64 `json:"epoch"`
		Seq   int64 `json:"seq"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Epoch != epoch || body.Seq != 1 {
		t.Fatalf("snapshot cursor %d-%d, want %d-1", body.Epoch, body.Seq, epoch)
	}
}

// TestStreamTenantScope checks that a patch of one tenant never reaches a
// stream of another tenant (ADR 0043 section 11.1).
func TestStreamTenantScope(t *testing.T) {
	t.Parallel()
	pool := streamDB(t)
	if _, err := pool.Exec(t.Context(), `INSERT INTO tenants (id, name) OVERRIDING SYSTEM VALUE VALUES (1, 'first'), (2, 'second')`); err != nil {
		t.Fatal(err)
	}
	h := livetest.Hub(t, pool, live.WithHeartbeat(time.Hour))
	stream := h.Stream(tenant("tenant_scope"))
	// Two users of tenant 1 and one user of tenant 2.
	a1 := livetest.Open(t, stream, "/api/live/tenant_scope/live", livetest.WithUser(auth.User{ID: 1, TenantID: 1}))
	a2 := livetest.Open(t, stream, "/api/live/tenant_scope/live", livetest.WithUser(auth.User{ID: 2, TenantID: 1}))
	b := livetest.Open(t, stream, "/api/live/tenant_scope/live", livetest.WithUser(auth.User{ID: 3, TenantID: 2}))
	for _, s := range []*livetest.Stream{a1, a2, b} {
		next(t, s, "ready")
	}
	put(t, pool, live.TenantKey("tenant_scope", 1), 10)
	for _, s := range []*livetest.Stream{a1, a2} {
		if _, p := next(t, s, "patch"); p.Changes[0].ID != "10" {
			t.Fatalf("a member of tenant 1 got %+v", p)
		}
	}
	for {
		ev, err := b.Next(300 * time.Millisecond)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil || ev.Name != "" {
			t.Fatalf("tenant 2 got %+v %v", ev, err)
		}
	}
	put(t, pool, live.TenantKey("tenant_scope", 2), 20)
	if _, p := next(t, b, "patch"); p.Seq != 1 || p.Changes[0].ID != "20" {
		t.Fatalf("tenant 2 got %+v", p)
	}
	// A user with no active tenant has no feed.
	problem(t, get(stream, "/api/live/tenant_scope/live", livetest.WithUser(auth.User{ID: 4})), http.StatusUnauthorized, "A signed-in user is required.", "")
}
