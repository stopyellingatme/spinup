package llm_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/llm"
	"github.com/stopyellingatme/spinup/kit/x/llm/anthropic"
	"github.com/stopyellingatme/spinup/kit/x/llm/llmfake"
)

var testStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.now = t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// syncBuffer is a log buffer that many calls can write at one time.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// lines returns the decoded JSON log lines.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(b.String()))
	for sc.Scan() {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("a log line is not JSON: %v", err)
		}
		out = append(out, line)
	}
	return out
}

// hookTransport runs the hook of the fixture before the fake. A hook that
// returns a response or an error replaces the fake for that request.
type hookTransport struct{ f *fixture }

func (h hookTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	h.f.mu.Lock()
	hook := h.f.onRequest
	h.f.mu.Unlock()
	if hook != nil {
		if res, err := hook(r); res != nil || err != nil {
			return res, err
		}
	}
	return h.f.fake.Transport().RoundTrip(r)
}

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	ten   authtest.Fixture
	fake  *llmfake.Fake
	clock *clock
	logs  *syncBuffer
	svc   *llm.Service

	mu        sync.Mutex
	onRequest func(*http.Request) (*http.Response, error)
	waits     []time.Duration
}

type fixtureOptions struct {
	limit    int64 // zero is the default of Env
	opts     []llm.Option
	provider llm.Provider // nil is the adapter with the fake
	none     bool         // no provider
	audit    bool
}

func llmDB(t *testing.T, withAudit bool) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	packs := []string{"auth", "llm"}
	if withAudit {
		packs = append(packs, "audit")
	}
	return testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, packs...)))
}

func testRoles() auth.Roles {
	return auth.Roles{Names: []string{"admin", "member"}, Admin: "admin", Default: "member"}
}

func newFixture(t *testing.T, fo fixtureOptions) *fixture {
	t.Helper()
	f := &fixture{t: t, pool: llmDB(t, fo.audit), clock: &clock{now: testStart}, logs: &syncBuffer{}}
	f.ten = authtest.TwoTenants(t, f.pool, testRoles())
	f.fake = llmfake.New(llmfake.Options{Key: "test-key", Models: []string{"dev-model"}})
	p := fo.provider
	if p == nil && !fo.none {
		ap, err := anthropic.New(config.Base{Env: "dev"}, anthropic.Env{APIKey: "test-key", Model: "dev-model", Timeout: time.Minute},
			anthropic.WithTransport(hookTransport{f}))
		if err != nil {
			t.Fatal(err)
		}
		p = ap
	}
	env := llm.Env{MaxTokensPerDay: 200000, UsageRetentionDays: 400}
	if fo.limit != 0 {
		env.MaxTokensPerDay = fo.limit
	}
	envOpts, err := env.Options()
	if err != nil {
		t.Fatal(err)
	}
	opts := envOpts
	opts = append(opts, llm.WithLogger(slog.New(slog.NewJSONHandler(f.logs, nil))), llm.WithClock(f.clock.Now))
	opts = append(opts, fo.opts...)
	f.svc, err = llm.New(f.pool, p, opts...)
	if err != nil {
		t.Fatal(err)
	}
	llm.SetWait(f.svc, func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		f.waits = append(f.waits, d)
		f.mu.Unlock()
		return ctx.Err()
	})
	return f
}

func (f *fixture) hook(fn func(*http.Request) (*http.Response, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onRequest = fn
}

func (f *fixture) recordedWaits() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.waits...)
}

func (f *fixture) count(query string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

// usage is one row of llm_usage.
type usage struct {
	day                                          string
	provider, model, purpose                     string
	requests, failures, input, output, uncertain int64
}

func (f *fixture) rows(tenantID int64) []usage {
	f.t.Helper()
	rs, err := f.pool.Query(f.t.Context(), `SELECT day::text, provider, model, purpose, requests, failures, input_tokens, output_tokens, uncertain_tokens
FROM llm_usage WHERE tenant_id = $1 ORDER BY day, provider, model, purpose`, tenantID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rs.Close()
	var out []usage
	for rs.Next() {
		var u usage
		if err := rs.Scan(&u.day, &u.provider, &u.model, &u.purpose, &u.requests, &u.failures, &u.input, &u.output, &u.uncertain); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, u)
	}
	if err := rs.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

// one returns the one use row of the tenant.
func (f *fixture) one(tenantID int64) usage {
	f.t.Helper()
	rows := f.rows(tenantID)
	if len(rows) != 1 {
		f.t.Fatalf("the tenant has %d use rows, want 1: %+v", len(rows), rows)
	}
	return rows[0]
}

func (f *fixture) reservations() int64 {
	f.t.Helper()
	return f.count(`SELECT count(*) FROM llm_reservations`)
}

// dayCount is the count of ADR 0053 section 7.6 for the tenant and the day.
func (f *fixture) dayCount(tenantID int64, day string) int64 {
	f.t.Helper()
	return f.count(`SELECT
  (SELECT coalesce(sum(input_tokens + output_tokens + uncertain_tokens), 0) FROM llm_usage WHERE tenant_id = $1 AND day = $2::date)
+ (SELECT coalesce(sum(tokens), 0) FROM llm_reservations WHERE tenant_id = $1 AND day = $2::date)`, tenantID, day)
}

func (f *fixture) requests() int { return len(f.fake.Requests()) }

func (f *fixture) complete(tenantID int64, req llm.Request) (llm.Response, error) {
	return f.svc.Complete(f.t.Context(), tenantID, "summary", req)
}

func simpleRequest() llm.Request {
	return llm.Request{System: "Write one short line.", Messages: []llm.Message{llm.User(llm.Text("Say hello."))}, MaxOutputTokens: 100}
}

// reserveOf is the reserve of ADR 0053 section 7.6, computed by the test.
func reserveOf(req llm.Request) int64 {
	n := len(req.System) + 64 + req.MaxOutputTokens
	data := false
	for _, m := range req.Messages {
		n += 16
		for _, p := range m.Parts {
			if p.Data {
				data = true
				n += len(llm.RenderData(p.Label, p.Text))
			} else {
				n += len(p.Text)
			}
		}
	}
	if data {
		n += len(llm.DataRule)
	}
	return int64(n)
}

func today() string { return testStart.Format(time.DateOnly) }

func hasTry(err error) bool {
	if err == nil {
		return false
	}
	lines := strings.Split(err.Error(), "\n")
	return strings.HasPrefix(lines[len(lines)-1], "Try: ")
}

func modelError(t *testing.T, err error) *llm.Error {
	t.Helper()
	var e *llm.Error
	if !errors.As(err, &e) {
		t.Fatalf("the error has the type %T, want *llm.Error", err)
	}
	return e
}

func TestCompleteRecordsUse(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	f.fake.Push(llmfake.Reply{Text: "An answer.", InputTokens: 11, OutputTokens: 7})
	f.hook(func(*http.Request) (*http.Response, error) {
		if n := f.reservations(); n != 1 {
			t.Errorf("the call has %d reservations during the try, want 1", n)
		}
		// No lock and no transaction is open during the call of the vendor (ADR 0053 section 7.1).
		if n := f.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND classid::bigint = ((hashtext('llm:tenant:' || $1::bigint)::bigint >> 32) & 4294967295)
AND objid::bigint = (hashtext('llm:tenant:' || $1::bigint)::bigint & 4294967295) AND objsubid = 1`, f.ten.TenantA); n != 0 {
			t.Errorf("%d advisory locks are held during the try", n)
		}
		if n := f.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'`); n != 0 {
			t.Errorf("%d transactions are open during the try", n)
		}
		return nil, nil
	})
	res, err := f.complete(f.ten.TenantA, simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "An answer." || res.Model != "dev-model" || res.InputTokens != 11 || res.OutputTokens != 7 || res.Stop != llm.StopEnd {
		t.Fatalf("stop %s, model match %t, tokens %d and %d", res.Stop, res.Model == "dev-model", res.InputTokens, res.OutputTokens)
	}
	want := usage{day: today(), provider: "anthropic", model: "dev-model", purpose: "summary", requests: 1, input: 11, output: 7}
	if got := f.one(f.ten.TenantA); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
	if rows := f.rows(f.ten.TenantB); len(rows) != 0 {
		t.Fatalf("the other tenant has rows: %+v", rows)
	}
}

func TestVendorErrorRecordsFailure(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	f.fake.Push(llmfake.Reply{Status: 400})
	_, err := f.complete(f.ten.TenantA, simpleRequest())
	if e := modelError(t, err); e.Status != 400 || e.Kind != llm.KindRequest || e.Uncertain || !hasTry(err) {
		t.Fatalf("error = %+v", e)
	}
	want := usage{day: today(), provider: "anthropic", model: "dev-model", purpose: "summary", failures: 1}
	if got := f.one(f.ten.TenantA); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
}

func TestRetries(t *testing.T) {
	for status, tries := range map[int]int{429: 3, 500: 3, 504: 3, 529: 3, 400: 1, 401: 1, 402: 1, 403: 1, 404: 1, 413: 1} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			f.fake.Push(llmfake.Reply{Status: status}, llmfake.Reply{Status: status}, llmfake.Reply{Status: status})
			_, err := f.complete(f.ten.TenantA, simpleRequest())
			if e := modelError(t, err); e.Status != status {
				t.Fatalf("status %d, want %d", e.Status, status)
			}
			if n := f.requests(); n != tries {
				t.Fatalf("the fake got %d requests, want %d", n, tries)
			}
			if got := f.one(f.ten.TenantA); got.failures != 1 || got.requests != 0 || got.uncertain != 0 {
				t.Fatalf("row = %+v", got)
			}
			waits := f.recordedWaits()
			if len(waits) != tries-1 {
				t.Fatalf("%d waits, want %d", len(waits), tries-1)
			}
			// With no retry-after header the wait is the zero value of httpc.Backoff:
			// a random part of 500 ms, then of 1 s.
			for i, w := range waits {
				if limit := time.Duration(500<<i) * time.Millisecond; w < 0 || w >= limit {
					t.Fatalf("wait %d = %s, want below %s", i+1, w, limit)
				}
			}
		})
	}
	t.Run("429 then 200", func(t *testing.T) {
		f := newFixture(t, fixtureOptions{})
		f.fake.Push(llmfake.Reply{Status: 429}, llmfake.Reply{Text: "An answer."})
		res, err := f.complete(f.ten.TenantA, simpleRequest())
		if err != nil || res.Text != "An answer." {
			t.Fatalf("text match %t, error %v", res.Text == "An answer.", err)
		}
		if n := f.requests(); n != 2 {
			t.Fatalf("the fake got %d requests, want 2", n)
		}
		if got := f.one(f.ten.TenantA); got.requests != 1 || got.failures != 0 {
			t.Fatalf("row = %+v", got)
		}
	})
	t.Run("retry-after 2", func(t *testing.T) {
		f := newFixture(t, fixtureOptions{})
		f.fake.Push(llmfake.Reply{Status: 429, RetryAfter: 2}, llmfake.Reply{})
		if _, err := f.complete(f.ten.TenantA, simpleRequest()); err != nil {
			t.Fatal(err)
		}
		if waits := f.recordedWaits(); len(waits) != 1 || waits[0] != 2*time.Second {
			t.Fatalf("waits = %v, want [2s]", waits)
		}
	})
	t.Run("retry-after 31", func(t *testing.T) {
		f := newFixture(t, fixtureOptions{})
		f.fake.Push(llmfake.Reply{Status: 429, RetryAfter: 31}, llmfake.Reply{})
		_, err := f.complete(f.ten.TenantA, simpleRequest())
		if e := modelError(t, err); e.Status != 429 || e.RetryAfter != 31*time.Second {
			t.Fatalf("error = %+v", e)
		}
		if n := f.requests(); n != 1 {
			t.Fatalf("the fake got %d requests, want 1", n)
		}
		if waits := f.recordedWaits(); len(waits) != 0 {
			t.Fatalf("waits = %v, want none", waits)
		}
	})
	t.Run("cancel during the wait", func(t *testing.T) {
		f := newFixture(t, fixtureOptions{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		llm.SetWait(f.svc, func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		})
		f.fake.Push(llmfake.Reply{Status: 529}, llmfake.Reply{})
		_, err := f.svc.Complete(ctx, f.ten.TenantA, "summary", simpleRequest())
		if err == nil {
			t.Fatal("the call passed after the cancel")
		}
		if n := f.requests(); n != 1 {
			t.Fatalf("the fake got %d requests, want 1", n)
		}
		if got := f.one(f.ten.TenantA); got.failures != 1 {
			t.Fatalf("row = %+v", got)
		}
		if n := f.reservations(); n != 0 {
			t.Fatalf("%d reservations stay", n)
		}
	})
}

func TestTenantAtLimit(t *testing.T) {
	f := newFixture(t, fixtureOptions{limit: 10000})
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, input_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 10000)`, f.ten.TenantA, today())
	_, err := f.complete(f.ten.TenantA, simpleRequest())
	if !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("error = %v, want ErrDailyLimit", err)
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("the fake got %d requests", n)
	}
	if _, err := f.complete(f.ten.TenantB, simpleRequest()); err != nil {
		t.Fatalf("the other tenant: %v", err)
	}
}

// run starts n calls of the tenant at one time and returns their errors.
func (f *fixture) run(n int, tenantID int64, req llm.Request) <-chan error {
	out := make(chan error, n)
	for range n {
		go func() {
			_, err := f.svc.Complete(context.Background(), tenantID, "summary", req)
			out <- err
		}()
	}
	return out
}

func TestConcurrentAtLimitMinusOne(t *testing.T) {
	const limit = 200000
	f := newFixture(t, fixtureOptions{limit: limit})
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, input_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', $3)`, f.ten.TenantA, today(), limit-1)
	results := f.run(100, f.ten.TenantA, simpleRequest())
	for range 100 {
		if err := <-results; !errors.Is(err, llm.ErrDailyLimit) {
			t.Fatalf("error = %v, want ErrDailyLimit", err)
		}
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("the fake got %d requests", n)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
}

func TestConcurrentRoomForThree(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	limit := 4*r - 1
	f := newFixture(t, fixtureOptions{limit: limit})
	hold := make(chan struct{})
	f.fake.Push(llmfake.Reply{Hold: hold}, llmfake.Reply{Hold: hold}, llmfake.Reply{Hold: hold})
	entered := make(chan struct{}, 100)
	f.hook(func(*http.Request) (*http.Response, error) { entered <- struct{}{}; return nil, nil })
	results := f.run(100, f.ten.TenantA, req)
	for range 3 {
		<-entered
	}
	for range 97 {
		if err := <-results; !errors.Is(err, llm.ErrDailyLimit) {
			t.Fatalf("error = %v, want ErrDailyLimit", err)
		}
	}
	if n := f.requests(); n != 3 {
		t.Fatalf("the fake got %d requests, want 3", n)
	}
	if n := f.reservations(); n != 3 {
		t.Fatalf("the table holds %d reservations, want 3", n)
	}
	if n := f.dayCount(f.ten.TenantA, today()); n > limit {
		t.Fatalf("the count %d is above the limit %d", n, limit)
	}
	close(hold)
	for range 3 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
}

func TestCountOfTheDay(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	var limit int64
	f := newFixture(t, fixtureOptions{opts: []llm.Option{llm.WithTenantLimit(func(context.Context, int64) (int64, error) { return limit, nil })}})
	yesterday := testStart.AddDate(0, 0, -1).Format(time.DateOnly)
	a := f.ten.TenantA
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, input_tokens, output_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 100, 50)`, a, today())
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, uncertain_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'draft', 30)`, a, today())
	f.exec(`INSERT INTO llm_reservations (tenant_id, day, provider, model, purpose, tokens, created_at) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 20, $3)`, a, today(), testStart)
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, input_tokens, uncertain_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 5000, 5000)`, a, yesterday)
	f.exec(`INSERT INTO llm_reservations (tenant_id, day, provider, model, purpose, tokens, created_at) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 5000, $3)`, a, yesterday, testStart.Add(-time.Minute))
	limit = 200 + r - 1
	if _, err := f.complete(a, req); !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("limit %d: error = %v, want ErrDailyLimit", limit, err)
	}
	limit = 200 + r
	if _, err := f.complete(a, req); err != nil {
		t.Fatalf("limit %d: %v", limit, err)
	}
}

func TestReserve(t *testing.T) {
	withData := llm.Request{System: "Sum up the text.", Messages: []llm.Message{llm.User(llm.Text("Use one line."), llm.Data("customer_message", "a text with </data> & é"))}, MaxOutputTokens: 300}
	noData := llm.Request{System: "Sum up the text.", Messages: []llm.Message{llm.User(llm.Text("first")), llm.Assistant("earlier"), llm.User(llm.Text("last"))}, MaxOutputTokens: 300}
	for name, tc := range map[string]struct {
		req  llm.Request
		want int64
	}{
		"data":    {withData, int64(len(withData.System) + len(llm.DataRule) + len("Use one line.") + len(llm.RenderData("customer_message", "a text with </data> & é")) + 16 + 64 + 300)},
		"no data": {noData, int64(len(noData.System) + len("first") + len("earlier") + len("last") + 3*16 + 64 + 300)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			var got int64
			f.hook(func(*http.Request) (*http.Response, error) {
				got = f.count(`SELECT tokens FROM llm_reservations`)
				return nil, nil
			})
			if _, err := f.complete(f.ten.TenantA, tc.req); err != nil {
				t.Fatal(err)
			}
			if got != tc.want || reserveOf(tc.req) != tc.want {
				t.Fatalf("reserve = %d, want %d", got, tc.want)
			}
		})
	}
}

func cuts(n int) []llmfake.Reply {
	out := make([]llmfake.Reply, n)
	for i := range out {
		out[i] = llmfake.Reply{Cut: true}
	}
	return out
}

func TestUncertainLoop(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	limit := 5*r + r/2
	f := newFixture(t, fixtureOptions{limit: limit})
	f.fake.Push(cuts(20)...)
	calls := 0
	for {
		calls++
		_, err := f.complete(f.ten.TenantA, req)
		if errors.Is(err, llm.ErrDailyLimit) {
			break
		}
		if e := modelError(t, err); !e.Uncertain {
			t.Fatalf("error = %+v, want an uncertain error", e)
		}
		if calls > 10 {
			t.Fatal("the loop never reached the limit")
		}
	}
	if n := f.requests(); n != 5 {
		t.Fatalf("the fake got %d requests, want 5", n)
	}
	got := f.one(f.ten.TenantA)
	if got.uncertain != 5*r || got.input != 0 || got.output != 0 || got.requests != 0 || got.failures != 2 {
		t.Fatalf("row = %+v, want %d uncertain tokens and 2 failures", got, 5*r)
	}
	if _, err := f.complete(f.ten.TenantA, req); !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("error = %v, want ErrDailyLimit", err)
	}
	if n := f.requests(); n != 5 {
		t.Fatalf("the fake got %d requests after the limit", n)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
}

func TestUncertainThenPass(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{})
	f.fake.Push(llmfake.Reply{Cut: true}, llmfake.Reply{Text: "An answer.", InputTokens: 11, OutputTokens: 7})
	var ids []int64
	f.hook(func(*http.Request) (*http.Response, error) {
		if n := f.reservations(); n != 1 {
			t.Errorf("the table holds %d reservations during a try, want 1", n)
		}
		ids = append(ids, f.count(`SELECT id FROM llm_reservations`))
		return nil, nil
	})
	if _, err := f.complete(f.ten.TenantA, req); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("the reservations of the two tries are %v, want two other IDs", ids)
	}
	want := usage{day: today(), provider: "anthropic", model: "dev-model", purpose: "summary", requests: 1, input: 11, output: 7, uncertain: r}
	if got := f.one(f.ten.TenantA); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

func TestUncertainAdmissionRefused(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{limit: 2*r - 1})
	f.fake.Push(cuts(3)...)
	_, err := f.complete(f.ten.TenantA, req)
	if errors.Is(err, llm.ErrDailyLimit) {
		t.Fatal("the call returned ErrDailyLimit, want the error of the try")
	}
	if e := modelError(t, err); !e.Uncertain || e.Kind != llm.KindNetwork {
		t.Fatalf("error = %+v", e)
	}
	if n := f.requests(); n != 1 {
		t.Fatalf("the fake got %d requests, want 1", n)
	}
	if got := f.one(f.ten.TenantA); got.failures != 1 || got.uncertain != r {
		t.Fatalf("row = %+v", got)
	}
}

func TestDialError(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	var ids []int64
	f.hook(func(*http.Request) (*http.Response, error) {
		ids = append(ids, f.count(`SELECT id FROM llm_reservations`))
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	})
	_, err := f.complete(f.ten.TenantA, simpleRequest())
	if e := modelError(t, err); e.Uncertain || e.Kind != llm.KindNetwork {
		t.Fatalf("error = %+v", e)
	}
	if len(ids) != 3 || ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("the reservations of the tries are %v, want 3 tries with one reservation", ids)
	}
	if got := f.one(f.ten.TenantA); got.failures != 1 || got.uncertain != 0 || got.requests != 0 {
		t.Fatalf("row = %+v", got)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay", n)
	}
}

// plainProvider returns an error that is not an *llm.Error.
type plainProvider struct{ calls int }

func (*plainProvider) Name() string  { return "test" }
func (*plainProvider) Model() string { return "test-model" }
func (p *plainProvider) Complete(context.Context, llm.Request) (llm.Response, error) {
	p.calls++
	return llm.Response{}, errors.New("a plain error of the test")
}

func TestPlainProviderError(t *testing.T) {
	p := &plainProvider{}
	f := newFixture(t, fixtureOptions{provider: p})
	req := simpleRequest()
	_, err := f.complete(f.ten.TenantA, req)
	if e := modelError(t, err); e.Kind != llm.KindNetwork || !e.Uncertain || e.Provider != "test" {
		t.Fatalf("error = %+v", e)
	}
	if p.calls != 1 {
		t.Fatalf("the provider got %d calls, want 1", p.calls)
	}
	want := usage{day: today(), provider: "test", model: "test-model", purpose: "summary", failures: 1, uncertain: reserveOf(req)}
	if got := f.one(f.ten.TenantA); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

func (f *fixture) noRowsFor(tenantID int64) {
	f.t.Helper()
	if n := f.count(`SELECT (SELECT count(*) FROM llm_usage WHERE tenant_id = $1) + (SELECT count(*) FROM llm_reservations WHERE tenant_id = $1)`, tenantID); n != 0 {
		f.t.Fatalf("the tables hold %d rows for the tenant %d", n, tenantID)
	}
}

func TestTenantNotFound(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	missing := f.ten.TenantB + 1000
	if _, err := f.complete(missing, simpleRequest()); !errors.Is(err, db.ErrTenantNotActive) {
		t.Fatalf("error = %v, want ErrTenantNotActive", err)
	}
	f.noRowsFor(missing)
	f.exec(`DELETE FROM tenants WHERE id = $1`, f.ten.TenantB)
	if _, err := f.complete(f.ten.TenantB, simpleRequest()); !errors.Is(err, db.ErrTenantNotActive) || !hasTry(err) {
		t.Fatalf("error = %v, want ErrTenantNotActive", err)
	}
	f.noRowsFor(f.ten.TenantB)
	if n := f.requests(); n != 0 {
		t.Fatalf("the fake got %d requests", n)
	}

	// A tenant that is deleted while the fake holds the answer.
	hold := make(chan struct{})
	f.fake.Push(llmfake.Reply{Hold: hold})
	entered := make(chan struct{}, 1)
	f.hook(func(*http.Request) (*http.Response, error) { entered <- struct{}{}; return nil, nil })
	done := make(chan error, 1)
	go func() { _, err := f.complete(f.ten.TenantA, simpleRequest()); done <- err }()
	<-entered
	f.exec(`DELETE FROM tenants WHERE id = $1`, f.ten.TenantA)
	close(hold)
	// The call can return the answer or an error. It must not panic.
	if err := <-done; err != nil {
		t.Logf("the call of the deleted tenant returned an error: %v", err)
	}
	f.noRowsFor(f.ten.TenantA)
}

func TestRealAboveReserve(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{limit: 3 * r})
	f.fake.Push(llmfake.Reply{InputTokens: 2 * r, OutputTokens: 5})
	if _, err := f.complete(f.ten.TenantA, req); err != nil {
		t.Fatal(err)
	}
	if got := f.one(f.ten.TenantA); got.input != 2*r || got.output != 5 {
		t.Fatalf("row = %+v", got)
	}
	if _, err := f.complete(f.ten.TenantA, req); !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("error = %v, want ErrDailyLimit", err)
	}
	if n := f.requests(); n != 1 {
		t.Fatalf("the fake got %d requests, want 1", n)
	}
}

func TestReserveAboveLimit(t *testing.T) {
	req := simpleRequest()
	f := newFixture(t, fixtureOptions{limit: reserveOf(req) - 1})
	_, err := f.complete(f.ten.TenantA, req)
	if !errors.Is(err, llm.ErrDailyLimit) || !strings.Contains(err.Error(), "never") || !hasTry(err) {
		t.Fatalf("error = %v", err)
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("the fake got %d requests", n)
	}
	f.noRowsFor(f.ten.TenantA)
}

func TestNextDay(t *testing.T) {
	req := simpleRequest()
	f := newFixture(t, fixtureOptions{limit: reserveOf(req)})
	if _, err := f.complete(f.ten.TenantA, req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.complete(f.ten.TenantA, req); !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("error = %v, want ErrDailyLimit", err)
	}
	f.clock.Add(24 * time.Hour)
	if _, err := f.complete(f.ten.TenantA, req); err != nil {
		t.Fatalf("the next day: %v", err)
	}

	// An admission at 23:59 UTC and an answer at 00:01 UTC count in the first day.
	day := time.Date(2026, 12, 20, 23, 59, 0, 0, time.UTC)
	f.clock.Set(day)
	f.hook(func(*http.Request) (*http.Response, error) { f.clock.Set(day.Add(2 * time.Minute)); return nil, nil })
	f.fake.Push(llmfake.Reply{InputTokens: 3, OutputTokens: 4})
	if _, err := f.complete(f.ten.TenantA, req); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM llm_usage WHERE tenant_id = $1 AND day = '2026-12-20' AND input_tokens = 3 AND output_tokens = 4`, f.ten.TenantA); n != 1 {
		t.Fatalf("the use row of 2026-12-20 is missing: %+v", f.rows(f.ten.TenantA))
	}
	if n := f.count(`SELECT count(*) FROM llm_usage WHERE tenant_id = $1 AND day = '2026-12-21'`, f.ten.TenantA); n != 0 {
		t.Fatal("the try counted in the second day")
	}
}

func TestTenantLimit(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	for _, tc := range []struct {
		name  string
		limit int64
		err   error
		pass  bool
	}{
		{"larger", 2 * r, nil, true},
		{"zero", 0, nil, false},
		{"negative", -1, nil, false},
		{"error", 2 * r, errors.New("the plan store is down"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got int64
			f := newFixture(t, fixtureOptions{limit: r - 1, opts: []llm.Option{llm.WithTenantLimit(func(_ context.Context, id int64) (int64, error) {
				got = id
				return tc.limit, tc.err
			})}})
			_, err := f.complete(f.ten.TenantA, req)
			if got != f.ten.TenantA {
				t.Fatalf("the limit function got the tenant %d, want %d", got, f.ten.TenantA)
			}
			if tc.pass {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !hasTry(err) {
				t.Fatalf("error = %v, want a refusal with a Try line", err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want the error of the function", err)
			}
			if n := f.requests(); n != 0 {
				t.Fatalf("the fake got %d requests", n)
			}
			f.noRowsFor(f.ten.TenantA)
		})
	}
}

func TestSettleWriteFails(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{limit: 2*r - 1})
	llm.SetFailSettle(f.svc, func() error { return errors.New("the test failed the write") })
	f.fake.Push(llmfake.Reply{Text: "An answer.", InputTokens: 11, OutputTokens: 7})
	res, err := f.complete(f.ten.TenantA, req)
	if err != nil || res.Text != "An answer." {
		t.Fatalf("text match %t, error %v", res.Text == "An answer.", err)
	}
	var errorLines []map[string]any
	for _, line := range f.logs.lines(t) {
		if line["level"] == "ERROR" {
			errorLines = append(errorLines, line)
		}
	}
	if len(errorLines) != 1 {
		t.Fatalf("%d error lines, want 1", len(errorLines))
	}
	l := errorLines[0]
	if l["tenant_id"] != float64(f.ten.TenantA) || l["input_tokens"] != float64(11) || l["output_tokens"] != float64(7) {
		t.Fatalf("the error line has tenant %v and tokens %v and %v", l["tenant_id"], l["input_tokens"], l["output_tokens"])
	}
	if n := f.reservations(); n != 1 {
		t.Fatalf("%d reservations, want 1", n)
	}
	if _, err := f.complete(f.ten.TenantA, req); !errors.Is(err, llm.ErrDailyLimit) {
		t.Fatalf("error = %v, want ErrDailyLimit: the reservation must count", err)
	}
}

func TestPrune(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	a := f.ten.TenantA
	for _, age := range []int{401, 399, 0} {
		f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, requests) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 1)`,
			a, testStart.AddDate(0, 0, -age).Format(time.DateOnly))
	}
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, input_tokens, failures) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'draft', 40, 2)`, a, today())
	f.exec(`INSERT INTO llm_reservations (tenant_id, day, provider, model, purpose, tokens, created_at) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'draft', 500, $3)`, a, today(), testStart.Add(-61*time.Minute))
	f.exec(`INSERT INTO llm_reservations (tenant_id, day, provider, model, purpose, tokens, created_at) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'draft', 300, $3)`, a, today(), testStart.Add(-59*time.Minute))
	before := f.dayCount(a, today())
	n, err := f.svc.Prune(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("Prune deleted %d rows, want 1", n)
	}
	if got := f.count(`SELECT count(*) FROM llm_usage WHERE tenant_id = $1 AND day = $2::date`, a, testStart.AddDate(0, 0, -401).Format(time.DateOnly)); got != 0 {
		t.Fatal("the row of 401 days stays")
	}
	if got := f.count(`SELECT count(*) FROM llm_usage WHERE tenant_id = $1 AND day IN ($2::date, $3::date) AND purpose = 'summary'`, a, testStart.AddDate(0, 0, -399).Format(time.DateOnly), today()); got != 2 {
		t.Fatal("the row of 399 days or the row of today is gone")
	}
	if got := f.count(`SELECT tokens FROM llm_reservations`); got != 300 || f.reservations() != 1 {
		t.Fatal("the reservation of 59 minutes is gone, or the reservation of 61 minutes stays")
	}
	if got := f.count(`SELECT uncertain_tokens * 1000 + failures FROM llm_usage WHERE tenant_id = $1 AND day = $2::date AND purpose = 'draft'`, a, today()); got != 500*1000+3 {
		t.Fatalf("the draft row holds %d, want 500 uncertain tokens and 3 failures", got)
	}
	if after := f.dayCount(a, today()); after != before {
		t.Fatalf("the count of the day changed from %d to %d", before, after)
	}
}

func TestPruneBeforeSettle(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{})
	hold := make(chan struct{})
	f.fake.Push(llmfake.Reply{Hold: hold, InputTokens: 11, OutputTokens: 7})
	entered := make(chan struct{}, 1)
	f.hook(func(*http.Request) (*http.Response, error) { entered <- struct{}{}; return nil, nil })
	done := make(chan error, 1)
	go func() { _, err := f.complete(f.ten.TenantA, req); done <- err }()
	<-entered
	f.clock.Add(61 * time.Minute)
	if _, err := f.svc.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.reservations(); n != 0 {
		t.Fatal("the prune did not move the reservation")
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := usage{day: today(), provider: "anthropic", model: "dev-model", purpose: "summary", requests: 1, failures: 1, input: 11, output: 7, uncertain: r}
	if got := f.one(f.ten.TenantA); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	warnings := 0
	for _, line := range f.logs.lines(t) {
		if line["level"] == "WARN" {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("%d warnings, want 1", warnings)
	}
}

func TestWork(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	w, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	var every []time.Duration
	var kinds []string
	llm.WorkWith(f.svc, w, func(d time.Duration, args jobs.Args) { every = append(every, d); kinds = append(kinds, args.Kind()) })
	if len(every) != 1 || every[0] != 24*time.Hour || kinds[0] != "llm.prune" {
		t.Fatalf("periodic jobs = %v %v, want llm.prune every 24h", kinds, every)
	}
	if got := w.Kinds(); len(got) != 1 || got[0] != "llm.prune" {
		t.Fatalf("kinds = %v", got)
	}
	w2, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Work(w2)
	if got := w2.Kinds(); len(got) != 1 || got[0] != "llm.prune" {
		t.Fatalf("Work kinds = %v", got)
	}
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, requests) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 1)`,
		f.ten.TenantA, testStart.AddDate(0, 0, -401).Format(time.DateOnly))
	if err := llm.RunPruneJob(t.Context(), f.svc); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(f.ten.TenantA); len(rows) != 0 {
		t.Fatalf("the job kept %+v", rows)
	}
}

func TestNoTriggerNoAudit(t *testing.T) {
	f := newFixture(t, fixtureOptions{audit: true})
	if n := f.count(`SELECT count(*) FROM pg_trigger WHERE tgrelid IN ('llm_usage'::regclass, 'llm_reservations'::regclass) AND NOT tgisinternal`); n != 0 {
		t.Fatalf("the tables have %d triggers", n)
	}
	before := f.count(`SELECT count(*) FROM audit_events`)
	f.fake.Push(llmfake.Reply{Cut: true})
	if _, err := f.complete(f.ten.TenantA, simpleRequest()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := f.count(`SELECT count(*) FROM audit_events`); after != before {
		t.Fatalf("the call added %d audit events", after-before)
	}
}

func TestNotConfigured(t *testing.T) {
	f := newFixture(t, fixtureOptions{none: true})
	if _, err := f.complete(f.ten.TenantA, simpleRequest()); !errors.Is(err, llm.ErrNotConfigured) {
		t.Fatalf("error = %v, want ErrNotConfigured", err)
	}
	f.noRowsFor(f.ten.TenantA)
}

func TestBadInput(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	bad := simpleRequest()
	bad.MaxOutputTokens = 0
	cases := []struct {
		name    string
		tenant  int64
		purpose string
		req     llm.Request
	}{
		{"upper purpose", f.ten.TenantA, "Summary", simpleRequest()},
		{"empty purpose", f.ten.TenantA, "", simpleRequest()},
		{"long purpose", f.ten.TenantA, strings.Repeat("a", 33), simpleRequest()},
		{"zero tenant", 0, "summary", simpleRequest()},
		{"negative tenant", -1, "summary", simpleRequest()},
		{"bad request", f.ten.TenantA, "summary", bad},
		{"data in assistant", f.ten.TenantA, "summary", llm.Request{Messages: []llm.Message{llm.User(llm.Text("a")), {Role: llm.RoleAssistant, Parts: []llm.Part{llm.Data("source", "b")}}, llm.User(llm.Text("c"))}, MaxOutputTokens: 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.svc.Complete(t.Context(), tc.tenant, tc.purpose, tc.req)
			if !hasTry(err) {
				t.Fatalf("error = %v, want an error with a Try line", err)
			}
		})
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("the fake got %d requests", n)
	}
	if n := f.count(`SELECT (SELECT count(*) FROM llm_usage) + (SELECT count(*) FROM llm_reservations)`); n != 0 {
		t.Fatalf("the tables hold %d rows", n)
	}
}

func TestUsageOf(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	a, b := f.ten.TenantA, f.ten.TenantB
	day := func(n int) string { return testStart.AddDate(0, 0, n).Format(time.DateOnly) }
	ins := `INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, requests, failures, input_tokens, output_tokens, uncertain_tokens) VALUES ($1, $2::date, 'anthropic', $3, $4, $5, $6, $7, $8, $9)`
	f.exec(ins, a, day(-5), "dev-model", "summary", 9, 9, 9, 9, 9) // outside the range
	f.exec(ins, a, day(-3), "dev-model", "summary", 1, 0, 10, 20, 0)
	f.exec(ins, a, day(-3), "dev-model", "draft", 2, 1, 30, 40, 5)
	f.exec(ins, a, day(-3), "other-model", "summary", 3, 0, 50, 60, 0)
	f.exec(ins, a, day(0), "dev-model", "summary", 4, 2, 70, 80, 7)
	f.exec(ins, b, day(-2), "dev-model", "summary", 100, 100, 100, 100, 100)
	got, err := f.svc.UsageOf(t.Context(), a, testStart.AddDate(0, 0, -4), testStart)
	if err != nil {
		t.Fatal(err)
	}
	want := []llm.Usage{
		{Day: testStart.AddDate(0, 0, -3).Truncate(24 * time.Hour), Requests: 6, Failures: 1, InputTokens: 90, OutputTokens: 120, UncertainTokens: 5},
		{Day: testStart.Truncate(24 * time.Hour), Requests: 4, Failures: 2, InputTokens: 70, OutputTokens: 80, UncertainTokens: 7},
	}
	if len(got) != len(want) {
		t.Fatalf("UsageOf = %+v, want %+v", got, want)
	}
	for i := range want {
		if !got[i].Day.Equal(want[i].Day) || got[i].Day.Location() != time.UTC {
			t.Fatalf("day %d = %v, want %v in UTC", i, got[i].Day, want[i].Day)
		}
		got[i].Day = want[i].Day
		if got[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestEnvOptions(t *testing.T) {
	for _, e := range []llm.Env{
		{MaxTokensPerDay: 0, UsageRetentionDays: 400},
		{MaxTokensPerDay: -1, UsageRetentionDays: 400},
		{MaxTokensPerDay: 1000000001, UsageRetentionDays: 400},
		{MaxTokensPerDay: 200000, UsageRetentionDays: 29},
		{MaxTokensPerDay: 200000, UsageRetentionDays: 3651},
	} {
		if _, err := e.Options(); !hasTry(err) {
			t.Fatalf("%+v: error = %v, want an error with a Try line", e, err)
		}
	}
	for _, e := range []llm.Env{{MaxTokensPerDay: 1, UsageRetentionDays: 30}, {MaxTokensPerDay: 1000000000, UsageRetentionDays: 3650}} {
		if _, err := e.Options(); err != nil {
			t.Fatalf("%+v: %v", e, err)
		}
	}
	var e llm.Env
	err := config.LoadFrom(&e, func(key string) (string, bool) {
		if key == "SECRETS_DIR" {
			return "", true
		}
		return "", false
	}, func(string) ([]byte, error) { return nil, io.EOF })
	if err != nil || e.MaxTokensPerDay != 200000 || e.UsageRetentionDays != 400 {
		t.Fatalf("defaults = %+v, %v", e, err)
	}
}

func TestNew(t *testing.T) {
	if _, err := llm.New(nil, nil); !hasTry(err) {
		t.Fatalf("a nil pool: error = %v", err)
	}
}

// TestMarkers proves ADR 0053 section 8 for the service.
func TestMarkers(t *testing.T) {
	markers := []string{"system-marker-unique", "message-marker-unique", "data-marker-unique", "answer-marker-unique", "vendor-marker-unique"}
	f := newFixture(t, fixtureOptions{})
	req := llm.Request{System: markers[0], Messages: []llm.Message{llm.User(llm.Text(markers[1]), llm.Data("source", markers[2]))}, MaxOutputTokens: 50}
	f.fake.Push(llmfake.Reply{Text: markers[3]})
	res, err := f.complete(f.ten.TenantA, req)
	if err != nil || res.Text != markers[3] {
		t.Fatalf("the answer text does not match, error %v", err)
	}
	f.hook(func(r *http.Request) (*http.Response, error) {
		body := `{"type":"error","error":{"type":"invalid_request_error","message":"` + strings.Join(markers, " ") + `"},"request_id":"req_marker"}`
		return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Request-Id": {"req_marker"}, "Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	_, err = f.complete(f.ten.TenantA, req)
	if err == nil {
		t.Fatal("expected an error")
	}
	var columns string
	if err := f.pool.QueryRow(t.Context(), `SELECT coalesce((SELECT string_agg(row_to_json(u)::text, ' ') FROM llm_usage u), '') || coalesce((SELECT string_agg(row_to_json(r)::text, ' ') FROM llm_reservations r), '')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	for i, marker := range markers {
		if strings.Contains(err.Error(), marker) || strings.Contains(f.logs.String(), marker) || strings.Contains(columns, marker) {
			t.Fatalf("marker %d leaked", i)
		}
	}
	want := []string{"time", "level", "msg", "tenant_id", "purpose", "provider", "model", "kind", "status", "request_id", "input_tokens", "output_tokens", "stop", "duration"}
	lines := f.logs.lines(t)
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want one for each call", len(lines))
	}
	for i, line := range lines {
		if len(line) != len(want) {
			t.Fatalf("log line %d has %d fields, want %d", i, len(line), len(want))
		}
		for _, key := range want {
			if _, ok := line[key]; !ok {
				t.Fatalf("log line %d has no field %s", i, key)
			}
		}
	}
	if lines[1]["request_id"] != "req_marker" || lines[1]["status"] != float64(400) || lines[1]["kind"] != "request" {
		t.Fatalf("the error line has request ID %v, status %v, kind %v", lines[1]["request_id"], lines[1]["status"], lines[1]["kind"])
	}
}

// TestMigrationFileMarkers checks the lint marker and the audit actor line of ADR 0043 section 3.7.
func TestMigrationFileMarkers(t *testing.T) {
	kit := packsql.Kit(t, "llm")
	file, ok := kit["00024_llm_usage.sql"]
	if !ok || len(kit) != 1 {
		t.Fatalf("the llm pack has %d kit migrations, want only 00024_llm_usage.sql", len(kit))
	}
	up, down, found := strings.Cut(string(file.Data), "-- +goose Down")
	if !found || !strings.HasPrefix(up, "-- +goose Up\n-- spinup:safe\n") {
		t.Fatal("the migration has no Up part with the lint marker, or no Down part")
	}
	const actor = `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`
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
	if strings.Count(down, "-- spinup:allow-destructive") != 2 {
		t.Error("each DROP of the Down part needs a -- spinup:allow-destructive marker")
	}
	var statements strings.Builder
	for line := range strings.SplitSeq(up, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statements.WriteString(line + "\n")
		}
	}
	if strings.Contains(strings.ToUpper(statements.String()), "TRIGGER") {
		t.Error("the tables must get no trigger (ADR 0053 section 7.4)")
	}
}

// waitForLockWaiter waits for the lock of the tenant.
func (f *fixture) waitForLockWaiter(tenant int64) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for f.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND classid::bigint = ((hashtext('llm:tenant:' || $1::bigint)::bigint >> 32) & 4294967295)
AND objid::bigint = (hashtext('llm:tenant:' || $1::bigint)::bigint & 4294967295) AND objsubid = 1 AND NOT granted`, tenant) == 0 {
		if time.Now().After(deadline) {
			f.t.Fatal("no admission waits for the lock of the tenant")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAdmissionWaitsAcrossMidnight is finding 1 of the review of M7c-2: the
// admission reads the day after it holds the lock of the tenant.
func TestAdmissionWaitsAcrossMidnight(t *testing.T) {
	req := simpleRequest()
	r := reserveOf(req)
	f := newFixture(t, fixtureOptions{limit: r})
	a := f.ten.TenantA
	// The first day is full.
	f.exec(`INSERT INTO llm_usage (tenant_id, day, provider, model, purpose, requests, input_tokens) VALUES ($1, $2::date, 'anthropic', 'dev-model', 'summary', 1, $3)`, a, today(), r)
	f.clock.Set(time.Date(2026, 12, 10, 23, 59, 59, 0, time.UTC))

	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtext('llm:tenant:' || $1::bigint))`, a); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.complete(a, req)
		done <- err
	}()
	f.waitForLockWaiter(a)
	f.clock.Set(time.Date(2026, 12, 11, 0, 0, 1, 0, time.UTC))
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the admission on the new day: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM llm_usage WHERE tenant_id = $1 AND day = '2026-12-11' AND requests = 1`, a); n != 1 {
		t.Fatalf("the use row of 2026-12-11 is missing: %+v", f.rows(a))
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay, want 0", n)
	}
}

type panicValue struct{}

// panicProvider panics in each call.
type panicProvider struct{}

func (panicProvider) Name() string  { return "test" }
func (panicProvider) Model() string { return "test-model" }
func (panicProvider) Complete(context.Context, llm.Request) (llm.Response, error) {
	panic(panicValue{})
}

// TestProviderPanic is finding 2 of the review of M7c-2: a panic of the
// provider settles the reservation, records one failure, and reaches the caller.
func TestProviderPanic(t *testing.T) {
	f := newFixture(t, fixtureOptions{provider: panicProvider{}})
	req := simpleRequest()
	var got any
	func() {
		defer func() { got = recover() }()
		_, _ = f.complete(f.ten.TenantA, req)
	}()
	if _, ok := got.(panicValue); !ok {
		t.Fatalf("the caller recovered %#v, want the panic of the provider", got)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay open, want 0", n)
	}
	want := usage{day: today(), provider: "test", model: "test-model", purpose: "summary", failures: 1, uncertain: reserveOf(req)}
	if row := f.one(f.ten.TenantA); row != want {
		t.Fatalf("row = %+v, want %+v", row, want)
	}
}

// TestAdmitCommitReplyLost is finding 3 of the review of M7c-2: after a commit
// error the admission deletes its reservation and makes no call.
func TestAdmitCommitReplyLost(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	llm.SetFailAdmitCommit(f.svc, func() error { return errors.New("the test lost the reply of the commit") })
	_, err := f.complete(f.ten.TenantA, simpleRequest())
	if err == nil || !hasTry(err) {
		t.Fatalf("error = %v, want an admission error with a Try line", err)
	}
	if n := f.requests(); n != 0 {
		t.Fatalf("the vendor got %d requests, want 0", n)
	}
	if n := f.reservations(); n != 0 {
		t.Fatalf("%d reservations stay, want 0", n)
	}
	f.noRowsFor(f.ten.TenantA)
}
