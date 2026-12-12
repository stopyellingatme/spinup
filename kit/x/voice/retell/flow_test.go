package retell_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// flowDB returns a pool on a new database with the kit migrations of the packs
// auth, jobs, and webhooks, and the River tables.
func flowDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "jobs", "webhooks")))
	hook := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard))
	if err := hook.AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	return pool
}

// delivery is one event that the fake sent.
type delivery struct {
	header http.Header
	body   []byte
}

// inProcess serves each request of the fake from h with no socket, and keeps a
// copy of each request.
type inProcess struct {
	h    http.Handler
	mu   sync.Mutex
	sent []delivery
}

func (p *inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.sent = append(p.sent, delivery{header: r.Header.Clone(), body: body})
	p.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(body))
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w.Result(), nil
}

type seen struct {
	tenant int64
	ev     voice.Event
}

func TestFlow(t *testing.T) {
	t.Parallel()
	pool := flowDB(t)
	ctx := t.Context()
	var tenant int64
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`).Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	// The fake sends each event to the webhook route of the module in the same process.
	target := &inProcess{}
	fake := retellfake.New(retellfake.Options{Key: retell.DevKey, Now: clock, Client: &http.Client{Transport: target}})
	// The adapter reads SPINUP_DEV_FAKES in dev, as an app does with spinup dev.
	p, err := retell.New(config.Base{Env: "dev"}, retell.Env{DevFakes: "http://127.0.0.1:8089"},
		retell.WithTransport(stripPrefix("/retell", fake.Transport())), retell.WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}

	known := map[string]int64{}
	resolve := func(_ context.Context, _ pgx.Tx, agentID string) (int64, error) {
		if id, ok := known[agentID]; ok {
			return id, nil
		}
		return 0, webhooks.ErrUnresolved
	}
	var mu sync.Mutex
	var got []seen
	handle := func(_ context.Context, _ pgx.Tx, tenantID int64, ev voice.Event) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, seen{tenantID, ev})
		return nil
	}
	jc, err := jobs.New(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	m, err := webhooks.New(pool, []webhooks.Binding{voice.Binding(p, resolve, handle)}, webhooks.WithJobs(jc),
		webhooks.WithClock(clock), webhooks.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, m)
	target.h = mux

	s := spec(voice.StoreContent, 30)
	s.EventsURL = "http://127.0.0.1:8080/api/webhooks/retell"
	ref, err := p.PutAgent(ctx, voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	known[ref.ID] = tenant
	fake.AddNumber(testNumber)
	if err := p.BindNumber(ctx, testNumber, ref); err != nil {
		t.Fatal(err)
	}

	in := retellfake.CallInput{AgentID: ref.ID, From: testCaller, To: testNumber, Transcript: "Agent: Hello.\nUser: Hi.", Summary: "A short call.", Duration: 30 * time.Second}
	callID, err := fake.Call(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if n := webhookstest.Run(t, m); n != 3 {
		t.Fatalf("Run = %d, want 3", n)
	}
	types := func() []voice.EventType {
		mu.Lock()
		defer mu.Unlock()
		var out []voice.EventType
		for _, s := range got {
			if s.tenant != tenant || s.ev.Call.ID != callID || s.ev.Call.AgentID != ref.ID {
				t.Fatalf("handled %+v, want the tenant %d and the call %s", s, tenant, callID)
			}
			out = append(out, s.ev.Type)
		}
		return out
	}
	if ts := types(); !slices.Equal(ts, []voice.EventType{voice.CallStarted, voice.CallEnded, voice.CallSummarized}) {
		t.Fatalf("handled %v", ts)
	}
	mu.Lock()
	last := got[2].ev.Call
	mu.Unlock()
	if last.Summary != in.Summary || last.Transcript != in.Transcript || last.From != testCaller || last.To != testNumber || !last.Inbound {
		t.Fatalf("the summarized call = %+v", last)
	}

	// A second copy of each event changes nothing.
	copies := slices.Clone(target.sent)
	if len(copies) != 3 {
		t.Fatalf("the fake sent %d events, want 3", len(copies))
	}
	for _, d := range copies {
		w := post(t, mux, d.header, d.body)
		if w.Code != http.StatusNoContent {
			t.Fatalf("a copy got %d %s, want 204", w.Code, w.Body)
		}
	}
	if n := webhookstest.Run(t, m); n != 0 {
		t.Fatalf("Run after the copies = %d, want 0", n)
	}
	if ts := types(); len(ts) != 3 {
		t.Fatalf("handled %v after the copies, want 3 events", ts)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM webhook_events WHERE source = 'retell' AND status = 'done' AND tenant_id = $1`, tenant); n != 3 {
		t.Fatalf("done events of the tenant = %d, want 3", n)
	}

	// A wrong signature gets 400 and makes no row.
	bad := copies[0].header.Clone()
	bad.Set(retell.SignatureHeader, retellfake.Sign("another-key", copies[0].body, now))
	if w := post(t, mux, bad, retellfake.Payload("call_started", in, "call_other")); w.Code != http.StatusBadRequest {
		t.Fatalf("a wrong signature got %d, want 400", w.Code)
	}

	// An event of an agent that the resolver does not know ends as unresolved.
	other, err := p.PutAgent(ctx, voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.Call(ctx, retellfake.CallInput{AgentID: other.ID, From: testCaller, To: testNumber}); err != nil {
		t.Fatal(err)
	}
	webhookstest.Run(t, m)
	if n := countRows(t, pool, `SELECT count(*) FROM webhook_events WHERE status = 'unresolved' AND tenant_id IS NULL`); n != 3 {
		t.Fatalf("unresolved events = %d, want 3", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM webhook_events`); n != 6 {
		t.Fatalf("events = %d, want 6", n)
	}
	if ts := types(); len(ts) != 3 {
		t.Fatalf("handled %v, want no event of the unknown agent", ts)
	}
}

func post(t *testing.T, h http.Handler, header http.Header, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/webhooks/retell", bytes.NewReader(body))
	r.Header = header.Clone()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// stripPrefix removes prefix from the path of each request, as the dev server
// for fakes does, and then calls next.
func stripPrefix(prefix string, next http.RoundTripper) http.RoundTripper {
	return roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Path = r.URL.Path[len(prefix):]
		r.URL.RawPath = ""
		return next.RoundTrip(r)
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
