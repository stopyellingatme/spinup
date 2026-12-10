package sms_test

import (
	"bytes"
	"context"
	"errors"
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
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/smstest"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// The numbers of the tests are from the range that is reserved for fiction.
const (
	person1 = "+15555550100"
	person2 = "+15555550101"
	person3 = "+15555550102"
	numA1   = "+15555550111"
	numA2   = "+15555550112"
	numB1   = "+15555550121"
	numFree = "+15555550131"
)

const (
	testSource = "test_sms"
	testSecret = "sms-test-secret"
	testBody   = "Synthetic reminder text"
)

var testStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *clock) Add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.now = c.now.Add(d) }

// lockedBuffer is a log buffer that goroutines can share.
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

// lazyPool returns a pool that never connects in the test. A query on it fails.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// needDB skips the test with no DATABASE_URL.
func needDB(t *testing.T) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
}

// smsDB returns a pool on a new database with the kit migrations of the packs
// auth, jobs, webhooks, and sms, and the River tables.
func smsDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	needDB(t)
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "jobs", "webhooks", "sms")))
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

func tenant(t testing.TB, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO tenants (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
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

func wantIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error %v, want %v", err, target)
	}
	wantTry(t, err)
}

// fixture is a service with two tenants. Tenant A holds numA1 and numA2, and tenant B holds numB1.
type fixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	clock  *clock
	logs   *lockedBuffer
	sender *smstest.Sender
	svc    *sms.Service
	A, B   int64
}

// newFixture builds the fixture. The options follow the defaults: the storage
// policy keep, the test clock, the log buffer, and the test receiver.
func newFixture(t *testing.T, opts ...sms.Option) *fixture {
	t.Helper()
	f := &fixture{t: t, pool: smsDB(t), clock: &clock{now: testStart}, logs: &lockedBuffer{}, sender: smstest.NewSender()}
	f.A, f.B = tenant(t, f.pool, "Tenant A"), tenant(t, f.pool, "Tenant B")
	all := append([]sms.Option{sms.WithVendorStorage(sms.KeepAtVendor), sms.WithClock(f.clock.Now),
		sms.WithLogger(slog.New(slog.NewTextHandler(f.logs, nil))), sms.WithReceiver(smstest.NewReceiver(testSource, testSecret))}, opts...)
	var err error
	f.svc, err = sms.New(f.pool, f.sender, all...)
	if err != nil {
		t.Fatal(err)
	}
	f.setNumber(f.A, numA1)
	f.setNumber(f.A, numA2)
	f.setNumber(f.B, numB1)
	return f
}

func (f *fixture) setNumber(tenantID int64, number string) {
	f.t.Helper()
	if err := f.svc.SetNumber(f.t.Context(), f.pool, tenantID, number); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) optIn(tenantID int64, number, ref string) {
	f.t.Helper()
	if err := f.svc.OptIn(f.t.Context(), f.pool, tenantID, number, "form", ref); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) optOut(tenantID int64, number, ref string) {
	f.t.Helper()
	if err := f.svc.OptOut(f.t.Context(), f.pool, tenantID, number, "call", ref); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) state(tenantID int64, number string) sms.State {
	f.t.Helper()
	st, err := f.svc.Consent(f.t.Context(), f.pool, tenantID, number)
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *fixture) ledger(tenantID int64, number string) []sms.Entry {
	f.t.Helper()
	list, err := f.svc.Ledger(f.t.Context(), f.pool, tenantID, number)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) send(tenantID int64, m sms.Message) (sms.Result, error) {
	f.t.Helper()
	return f.svc.Send(f.t.Context(), tenantID, m)
}

func (f *fixture) requests() int { return len(f.sender.Requests()) }

func (f *fixture) count(sql string, args ...any) int {
	f.t.Helper()
	return count(f.t, f.pool, sql, args...)
}

// msg is a text from numA1 to person1 with the key.
func msg(key string) sms.Message {
	return sms.Message{To: person1, From: numA1, Body: testBody, Key: key}
}

// text is one row of sms_messages, as the tests read it.
type text struct {
	ID         int64
	TenantID   int64
	Key        string
	To         *string
	Body       *string
	Status     string
	Code       string
	ProviderID string
	PrunedAt   *time.Time
	Redacted   *time.Time
}

func (f *fixture) text(tenantID int64, key string) (text, bool) {
	f.t.Helper()
	var x text
	err := f.pool.QueryRow(f.t.Context(), `SELECT id, tenant_id, idempotency_key, to_number, body, status, error_code, provider_id, pruned_at, vendor_redacted_at
FROM sms_messages WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, key).
		Scan(&x.ID, &x.TenantID, &x.Key, &x.To, &x.Body, &x.Status, &x.Code, &x.ProviderID, &x.PrunedAt, &x.Redacted)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return x, true
}

// hooks is a webhooks module with the binding of the service.
type hooks struct {
	f *fixture
	m *webhooks.Module
	// calls holds each text that handle got.
	mu    sync.Mutex
	calls []handled
}

type handled struct {
	tenantID int64
	in       sms.Inbound
}

// newHooks builds the module. handle runs after the record of the call. It can be nil.
func (f *fixture) newHooks(handle sms.HandleInbound, opts ...webhooks.Option) *hooks {
	f.t.Helper()
	h := &hooks{f: f}
	b, err := f.svc.Binding(func(ctx context.Context, tx pgx.Tx, tenantID int64, in sms.Inbound) error {
		h.mu.Lock()
		h.calls = append(h.calls, handled{tenantID, in})
		h.mu.Unlock()
		if handle != nil {
			return handle(ctx, tx, tenantID, in)
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	jc, err := jobs.New(f.pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		f.t.Fatal(err)
	}
	all := append([]webhooks.Option{webhooks.WithJobs(jc), webhooks.WithClock(f.clock.Now),
		webhooks.WithLogger(slog.New(slog.NewTextHandler(f.logs, nil)))}, opts...)
	h.m, err = webhooks.New(f.pool, []webhooks.Binding{b}, all...)
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

// post sends a signed reply of a person and returns the ID of the event, or 0 when the module stored no new event.
func (h *hooks) post(in sms.Inbound) int64 {
	h.f.t.Helper()
	before := h.f.count(`SELECT coalesce(max(id), 0) FROM webhook_events`)
	w := webhookstest.Post(h.f.t, h.m, testSource, testSecret, smstest.Payload(in))
	h.check(w)
	after := h.f.count(`SELECT coalesce(max(id), 0) FROM webhook_events`)
	if after == before {
		return 0
	}
	return int64(after)
}

func (h *hooks) check(w *httptest.ResponseRecorder) {
	h.f.t.Helper()
	if w.Code != 204 {
		h.f.t.Fatalf("post: %d %s, want 204", w.Code, w.Body)
	}
}

func (h *hooks) run() {
	h.f.t.Helper()
	webhookstest.Run(h.f.t, h.m)
}

// runOnly works the pending event id and no other pending event. It hides each
// other pending event as failed with no try, runs, and then queues them again with Replay.
func (h *hooks) runOnly(id int64) {
	h.f.t.Helper()
	ctx := h.f.t.Context()
	rows, err := h.f.pool.Query(ctx, `UPDATE webhook_events SET status = 'failed' WHERE status = 'pending' AND id <> $1 RETURNING id`, id)
	if err != nil {
		h.f.t.Fatal(err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		h.f.t.Fatal(err)
	}
	h.run()
	for _, other := range hidden {
		if err := h.m.Replay(ctx, other, false); err != nil {
			h.f.t.Fatal(err)
		}
	}
}

func (h *hooks) status(id int64) string {
	h.f.t.Helper()
	var s string
	if err := h.f.pool.QueryRow(h.f.t.Context(), `SELECT status FROM webhook_events WHERE id = $1`, id).Scan(&s); err != nil {
		h.f.t.Fatalf("read event %d: %v", id, err)
	}
	return s
}

func (h *hooks) receivedAt(id int64) time.Time {
	h.f.t.Helper()
	var at time.Time
	if err := h.f.pool.QueryRow(h.f.t.Context(), `SELECT received_at FROM webhook_events WHERE id = $1`, id).Scan(&at); err != nil {
		h.f.t.Fatalf("read event %d: %v", id, err)
	}
	return at
}

func (h *hooks) handled() []handled {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]handled(nil), h.calls...)
}

// reply returns a reply of a person to a number.
func reply(id, from, to, body string) sms.Inbound {
	return sms.Inbound{ID: id, From: from, To: to, Body: body}
}
