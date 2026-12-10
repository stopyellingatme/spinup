package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

const (
	testSource = "test"
	testSecret = "test-secret-one"
)

var testStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: testStart} }

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *clock) Add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.now = c.now.Add(d) }

// lockedBuffer is a log buffer that the worker goroutines can share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

// hooksDB returns a pool on a new database with the kit migrations of the
// packs auth, jobs, and webhooks, the packs in extra, and the River tables.
func hooksDB(t *testing.T, extra ...string) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	packs := append([]string{"auth", "jobs", "webhooks"}, extra...)
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, packs...)))
	// Move the tenant IDs past the user IDs, so a test that mixes the two IDs fails.
	exec(t, pool, `SELECT setval(pg_get_serial_sequence('tenants', 'id'), 1000)`)
	hook := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard))
	if err := hook.AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func exec(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func count(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func jobCount(t testing.TB, pool *pgxpool.Pool) int {
	t.Helper()
	return count(t, pool, `SELECT count(*) FROM river_job WHERE kind = $1`, webhooks.KindProcess)
}

// row is one stored event, as the tests read it.
type row struct {
	ID          int64
	Source      string
	Key         string
	Type        string
	TenantID    *int64
	Payload     []byte
	Status      string
	Attempts    int
	Code        string
	Text        string
	ReceivedAt  time.Time
	QueuedAt    time.Time
	ProcessedAt *time.Time
}

const rowColumns = `id, source, event_key, event_type, tenant_id, payload, status, attempts, last_error_code, last_error, received_at, queued_at, processed_at`

func scanRow(r pgx.Row) (row, error) {
	var e row
	err := r.Scan(&e.ID, &e.Source, &e.Key, &e.Type, &e.TenantID, &e.Payload, &e.Status, &e.Attempts, &e.Code, &e.Text, &e.ReceivedAt, &e.QueuedAt, &e.ProcessedAt)
	return e, err
}

func rows(t testing.TB, pool *pgxpool.Pool) []row {
	t.Helper()
	list, err := pool.Query(t.Context(), `SELECT `+rowColumns+` FROM webhook_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(list, func(r pgx.CollectableRow) (row, error) { return scanRow(r) })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func event(t testing.TB, pool *pgxpool.Pool, id int64) row {
	t.Helper()
	e, err := scanRow(pool.QueryRow(t.Context(), `SELECT `+rowColumns+` FROM webhook_events WHERE id = $1`, id))
	if err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return e
}

func onlyEvent(t testing.TB, pool *pgxpool.Pool) row {
	t.Helper()
	list := rows(t, pool)
	if len(list) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(list), list)
	}
	return list[0]
}

// body returns a synthetic event body of the test source.
func body(typ, id string, extra ...string) []byte {
	fields := map[string]string{"type": typ, "id": id}
	for i := 0; i+1 < len(extra); i += 2 {
		fields[extra[i]] = extra[i+1]
	}
	data, _ := json.Marshal(fields)
	return data
}

// calls counts the calls of a handler and keeps the last event.
type calls struct {
	mu   sync.Mutex
	n    int
	last webhooks.Event
}

func (c *calls) add(ev webhooks.Event) { c.mu.Lock(); defer c.mu.Unlock(); c.n++; c.last = ev }

func (c *calls) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

func (c *calls) event() webhooks.Event { c.mu.Lock(); defer c.mu.Unlock(); return c.last }

func noTenant(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil }

// fixture is a module with one binding of the test source.
type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clock *clock
	logs  *lockedBuffer
	m     *webhooks.Module
}

// newFixture builds a module on pool with binding (its source defaults to the
// test source) and a jobs client.
func newFixture(t *testing.T, pool *pgxpool.Pool, b webhooks.Binding, opts ...webhooks.Option) *fixture {
	t.Helper()
	f := &fixture{t: t, pool: pool, clock: newClock(), logs: &lockedBuffer{}}
	if b.Source == nil {
		b.Source = webhookstest.Source(testSource, testSecret)
	}
	if b.Resolver == nil {
		b.Resolver = noTenant
	}
	jc, err := jobs.New(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	all := append([]webhooks.Option{webhooks.WithJobs(jc), webhooks.WithClock(f.clock.Now),
		webhooks.WithLogger(slog.New(slog.NewTextHandler(f.logs, nil))), webhooks.WithOrigin("https://hooks.example.test")}, opts...)
	f.m, err = webhooks.New(pool, []webhooks.Binding{b}, all...)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) post(b []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	return webhookstest.Post(f.t, f.m, testSource, testSecret, b)
}

func (f *fixture) postOK(b []byte) {
	f.t.Helper()
	if w := f.post(b); w.Code != 204 || w.Body.Len() != 0 {
		f.t.Fatalf("post: %d %q, want 204 with no body", w.Code, w.Body)
	}
}

func (f *fixture) run() int {
	f.t.Helper()
	return webhookstest.Run(f.t, f.m)
}

func (f *fixture) command(args ...string) (string, error) {
	f.t.Helper()
	var out bytes.Buffer
	err := f.m.RunCommand(f.t.Context(), args, &out)
	return out.String(), err
}

func wantTry(t testing.TB, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error, want an error with a Try: line")
	}
	if !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("error %q has no Try: line", err)
	}
}
