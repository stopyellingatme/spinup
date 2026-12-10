package retell_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// marker is a text that no answer and no log line of the tool route may hold.
const marker = "MARKER-7f3a-secret-of-a-caller"

// bodyMarker is a text in the request body: in the arguments and in a call
// field. No answer and no log line of the tool route may hold it.
const bodyMarker = "BODYMARK-91c4-text-of-a-request"

// panicJSON is a result value whose MarshalJSON panics with the marker.
type panicJSON struct{}

func (panicJSON) MarshalJSON() ([]byte, error) { panic(marker) }

// blockJSON is a result value whose MarshalJSON blocks until release closes.
type blockJSON struct{ release chan struct{} }

func (b blockJSON) MarshalJSON() ([]byte, error) {
	<-b.release
	return []byte(`"` + marker + `"`), nil
}

// lockedBuffer is a log sink for parallel writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// toolDB returns a pool with the kit migrations of auth and apikeys, the app
// table voice_agents, and the tenants A and B with one agent each.
func toolDB(t *testing.T) (*pgxpool.Pool, authtest.Fixture) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "apikeys")))
	if _, err := pool.Exec(t.Context(), `CREATE TABLE voice_agents (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    agent_id text NOT NULL UNIQUE,
    UNIQUE (tenant_id, id)
)`); err != nil {
		t.Fatal(err)
	}
	return pool, authtest.TwoTenants(t, pool, auth.DefaultRoles())
}

// resolveAgent is the resolver of the app. The agent ID agent_broken makes it fail with the marker.
func resolveAgent(calls *atomic.Int64) voice.ResolveAgent {
	return func(ctx context.Context, tx pgx.Tx, agentID string) (int64, error) {
		calls.Add(1)
		if agentID == "agent_broken" {
			return 0, errors.New(marker)
		}
		var tenantID int64
		err := tx.QueryRow(ctx, `-- spinup:tenant-scope resolver: the signed agent ID of a tool call finds the tenant
SELECT tenant_id FROM voice_agents WHERE agent_id = $1`, agentID).Scan(&tenantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, webhooks.ErrUnresolved
		}
		return tenantID, err
	}
}

type toolRun struct {
	tenant int64
	call   voice.ToolCall
}

type toolRecorder struct {
	mu   sync.Mutex
	runs []toolRun
}

func (r *toolRecorder) add(tenant int64, call voice.ToolCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, toolRun{tenant, call})
}

func (r *toolRecorder) all() []toolRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]toolRun(nil), r.runs...)
}

// toolSet returns the tools of the test. Each one records its run.
// release unblocks the result of marshal_block_tool.
func toolSet(rec *toolRecorder, release chan struct{}) map[string]voice.Tool {
	return map[string]voice.Tool{
		"marshal_panic_tool": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			return map[string]any{"value": panicJSON{}}, nil
		},
		"marshal_block_tool": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			return map[string]any{"value": blockJSON{release: release}}, nil
		},
		"lookup_order": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			return map[string]any{"status": "shipped", "tenant": tenantID}, nil
		},
		"fail_tool": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			return nil, errors.New("the tool failed: " + marker)
		},
		"panic_tool": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			panic(marker)
		},
		"slow_tool": func(ctx context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			return map[string]any{"late": marker}, nil
		},
		"big_tool": func(_ context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
			rec.add(tenantID, call)
			return map[string]any{"text": marker + strings.Repeat("a", retell.MaxToolResult)}, nil
		},
	}
}

func TestToolRoute(t *testing.T) {
	t.Parallel()
	pool, fx := toolDB(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	f, p := newPair(t, retell.Env{}, retell.WithClock(clock))

	// Put one agent for each tenant, with the tool lookup_order.
	s := spec(voice.StoreContent, 30)
	s.Tools = []voice.ToolSpec{toolSpec(t, "lookup_order")}
	agents := map[int64]string{}
	for _, tenant := range []int64{fx.TenantA, fx.TenantB} {
		ref, err := p.PutAgent(ctx, voice.AgentRef{}, s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO voice_agents (tenant_id, agent_id) VALUES ($1, $2)`, tenant, ref.ID); err != nil {
			t.Fatal(err)
		}
		agents[tenant] = ref.ID
	}
	if a, _ := f.Agent(agents[fx.TenantA]); len(a.Tools) != 1 || a.Tools[0].URL != toolOrigin+"/api/voice/tools/lookup_order" {
		t.Fatalf("agent tools = %+v", a.Tools)
	}

	var resolverCalls atomic.Int64
	rec := &toolRecorder{}
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h, err := voice.ToolHandler(p, pool, resolveAgent(&resolverCalls), toolSet(rec, release),
		voice.WithToolClock(clock), voice.WithToolTimeout(200*time.Millisecond),
		voice.WithToolLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(voice.ToolPattern, h)
	// The recover middleware of the app logs a panic value. A panic that escapes
	// the handler puts the marker in the log.
	route := httpx.Chain(mux, httpx.RequestID(), httpx.Recover(logger))

	signed := func(body []byte, at time.Time) http.Header {
		return http.Header{retell.SignatureHeader: {retellfake.Sign(testKey, body, at)}, "Content-Type": {"application/json"}}
	}
	payload := func(agent, name string, args map[string]any) []byte {
		return retellfake.ToolPayload(retellfake.ToolCallInput{AgentID: agent, Name: name, Args: args, CallID: "call_1"})
	}
	agentA := agents[fx.TenantA]
	// marked is a body with bodyMarker in the arguments and in the call field from_number.
	marked := func(name string) []byte {
		return retellfake.ToolPayload(retellfake.ToolCallInput{AgentID: agentA, Name: name, CallID: "call_1",
			Args: map[string]any{"note": bodyMarker}, FromNumber: bodyMarker})
	}
	big := append(payload(agentA, "lookup_order", nil), bytes.Repeat([]byte(" "), voice.ToolMaxBody)...)

	type tcase struct {
		name       string
		path       string
		body       []byte
		header     http.Header
		status     int
		runs       int
		resolves   int64
		code       string
		wantTenant int64
	}
	sign := func(b []byte) http.Header { return signed(b, now) }
	okBody := payload(agentA, "lookup_order", map[string]any{"order": "A-100"})
	crossBody := payload(agentA, "lookup_order", map[string]any{"tenant_id": fx.TenantB, "tenantId": fx.TenantB})
	wrongName := payload(agentA, "lookup_order", nil)
	cases := []tcase{
		{name: "a signed call", path: "lookup_order", body: okBody, header: sign(okBody), status: 200, runs: 1, resolves: 1, wantTenant: fx.TenantA},
		{name: "the tenant of tenant B in args", path: "lookup_order", body: crossBody, header: sign(crossBody), status: 200, runs: 1, resolves: 1, wantTenant: fx.TenantA},
		{name: "a body over the limit", path: "lookup_order", body: big, header: sign(big), status: 413},
		{name: "a wrong signature", path: "lookup_order", body: okBody, header: http.Header{retell.SignatureHeader: {retellfake.Sign("another-key", okBody, now)}}, status: 400},
		{name: "a wrong signature of a marked body", path: "lookup_order", body: marked("lookup_order"), header: http.Header{retell.SignatureHeader: {retellfake.Sign("another-key", marked("lookup_order"), now)}}, status: 400},
		{name: "an old timestamp", path: "lookup_order", body: okBody, header: signed(okBody, now.Add(-6*time.Minute)), status: 400},
		{name: "no signature", path: "lookup_order", body: okBody, header: http.Header{}, status: 400},
		{name: "a body that is not a tool call", path: "lookup_order", body: []byte(`{"order":"A-100"}`), header: sign([]byte(`{"order":"A-100"}`)), status: 400},
		{name: "a name that differs from the path", path: "fail_tool", body: wrongName, header: sign(wrongName), status: 400},
		{name: "an unknown tool", path: "unknown_tool", body: payload(agentA, "unknown_tool", nil), header: sign(payload(agentA, "unknown_tool", nil)), status: 404},
		{name: "an unknown agent", path: "lookup_order", body: payload("agent_unknown", "lookup_order", nil), header: sign(payload("agent_unknown", "lookup_order", nil)), status: 404, resolves: 1},
		{name: "a resolver error", path: "lookup_order", body: payload("agent_broken", "lookup_order", nil), header: sign(payload("agent_broken", "lookup_order", nil)), status: 500, resolves: 1, code: "resolver_error"},
		{name: "a tool error", path: "fail_tool", body: payload(agentA, "fail_tool", nil), header: sign(payload(agentA, "fail_tool", nil)), status: 500, runs: 1, resolves: 1, code: "tool_error", wantTenant: fx.TenantA},
		{name: "a tool panic", path: "panic_tool", body: payload(agentA, "panic_tool", nil), header: sign(payload(agentA, "panic_tool", nil)), status: 500, runs: 1, resolves: 1, code: "panic", wantTenant: fx.TenantA},
		{name: "a passed time limit", path: "slow_tool", body: payload(agentA, "slow_tool", nil), header: sign(payload(agentA, "slow_tool", nil)), status: 500, runs: 1, resolves: 1, code: "timeout", wantTenant: fx.TenantA},
		{name: "a tool error of a marked body", path: "fail_tool", body: marked("fail_tool"), header: sign(marked("fail_tool")), status: 500, runs: 1, resolves: 1, code: "tool_error", wantTenant: fx.TenantA},
		{name: "a tool panic of a marked body", path: "panic_tool", body: marked("panic_tool"), header: sign(marked("panic_tool")), status: 500, runs: 1, resolves: 1, code: "panic", wantTenant: fx.TenantA},
		{name: "a passed time limit of a marked body", path: "slow_tool", body: marked("slow_tool"), header: sign(marked("slow_tool")), status: 500, runs: 1, resolves: 1, code: "timeout", wantTenant: fx.TenantA},
		{name: "a panic of the result encoding", path: "marshal_panic_tool", body: payload(agentA, "marshal_panic_tool", nil), header: sign(payload(agentA, "marshal_panic_tool", nil)), status: 500, runs: 1, resolves: 1, code: "panic", wantTenant: fx.TenantA},
		{name: "a result encoding that blocks", path: "marshal_block_tool", body: payload(agentA, "marshal_block_tool", nil), header: sign(payload(agentA, "marshal_block_tool", nil)), status: 500, runs: 1, resolves: 1, code: "timeout", wantTenant: fx.TenantA},
		{name: "a result over the limit", path: "big_tool", body: payload(agentA, "big_tool", nil), header: sign(payload(agentA, "big_tool", nil)), status: 500, runs: 1, resolves: 1, code: "result_error", wantTenant: fx.TenantA},
	}
	for i, c := range cases {
		// The cases run one after the other: each one counts the runs of the tools and the resolver.
		beforeRuns, beforeResolves, beforeLog := len(rec.all()), resolverCalls.Load(), len(logs.String())
		requestID := "req-tool-" + string(rune('a'+i))
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/voice/tools/"+c.path, bytes.NewReader(c.body))
		r.Header = c.header.Clone()
		r.Header.Set("X-Request-ID", requestID)
		w := httptest.NewRecorder()
		route.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%s: status %d %s, want %d", c.name, w.Code, w.Body, c.status)
			continue
		}
		runs := rec.all()[beforeRuns:]
		if len(runs) != c.runs {
			t.Errorf("%s: the tools ran %d times, want %d", c.name, len(runs), c.runs)
		}
		if n := resolverCalls.Load() - beforeResolves; n != c.resolves {
			t.Errorf("%s: the resolver ran %d times, want %d", c.name, n, c.resolves)
		}
		if c.wantTenant != 0 && len(runs) == 1 && runs[0].tenant != c.wantTenant {
			t.Errorf("%s: the tool ran with the tenant %d, want %d", c.name, runs[0].tenant, c.wantTenant)
		}
		line := logs.String()[beforeLog:]
		for _, m := range []string{marker, bodyMarker} {
			if strings.Contains(w.Body.String(), m) {
				t.Errorf("%s: the answer holds the marker %s: %s", c.name, m, w.Body)
			}
			if strings.Contains(line, m) {
				t.Errorf("%s: the log holds the marker %s: %s", c.name, m, line)
			}
		}
		if c.status == 200 {
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("%s: Content-Type = %q", c.name, ct)
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["status"] != "shipped" || got["tenant"] != float64(fx.TenantA) {
				t.Errorf("%s: body = %s", c.name, w.Body)
			}
			if len(runs) == 1 && (runs[0].call.Call.AgentID != agentA || runs[0].call.Call.ID != "call_1" || runs[0].call.Name != "lookup_order") {
				t.Errorf("%s: the tool got %+v", c.name, runs[0].call)
			}
			continue
		}
		var prob struct {
			Detail    string `json:"detail"`
			RequestID string `json:"request_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &prob); err != nil {
			t.Errorf("%s: the answer is not a problem: %s", c.name, w.Body)
			continue
		}
		lines := strings.Split(prob.Detail, "\n")
		if !strings.HasPrefix(lines[len(lines)-1], "Try: ") || prob.RequestID != requestID {
			t.Errorf("%s: the problem %s has no Try: line or no request ID", c.name, w.Body)
		}
		if c.code != "" {
			for _, want := range []string{`"code":"` + c.code + `"`, `"tool":"` + c.path + `"`, `"request_id":"` + requestID + `"`, `"cause_type":`} {
				if !strings.Contains(line, want) {
					t.Errorf("%s: the log line %s does not hold %s", c.name, line, want)
				}
			}
		}
		if c.status == 400 && c.name != "a body that is not a tool call" && c.name != "a name that differs from the path" {
			if !strings.Contains(line, `"request_id":"`+requestID+`"`) {
				t.Errorf("%s: the log line %s does not hold the request ID", c.name, line)
			}
		}
	}
}

// TestToolRouteMount mounts the handler as an app does: as a public route
// beside the session and API key middleware (ADR 0049 section T2.1).
func TestToolRouteMount(t *testing.T) {
	t.Parallel()
	pool, fx := toolDB(t)
	ctx := t.Context()
	now := time.Now()
	_, p := newPair(t, retell.Env{})
	s := spec(voice.StoreContent, 30)
	s.Tools = []voice.ToolSpec{toolSpec(t, "lookup_order")}
	ref, err := p.PutAgent(ctx, voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO voice_agents (tenant_id, agent_id) VALUES ($1, $2)`, fx.TenantA, ref.ID); err != nil {
		t.Fatal(err)
	}
	keys, err := apikeys.NewStore(pool, apikeys.Config{Prefix: "app", DefaultPlan: "free", MaxKeys: 5,
		Plans: map[string]apikeys.Plan{"free": {PerMinute: 60, PerDay: 1000}}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithSecureCookie(false), auth.WithBearer(keys))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	var resolves atomic.Int64
	rec := &toolRecorder{}
	quiet := slog.New(slog.DiscardHandler)
	h, err := voice.ToolHandler(p, pool, resolveAgent(&resolves), toolSet(rec, nil), voice.WithToolLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	server := app.New(app.WithLogger(quiet), app.WithMiddleware(a.Middleware(), keys.Middleware()),
		app.WithPublicRoute(voice.ToolPattern, h, app.PublicMaxBody(voice.ToolMaxBody))).Handler()

	body := retellfake.ToolPayload(retellfake.ToolCallInput{AgentID: ref.ID, Name: "lookup_order", CallID: "call_mount"})
	send := func(sig string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/voice/tools/lookup_order", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer not-a-key")
		if sig != "" {
			r.Header.Set(retell.SignatureHeader, sig)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		return w
	}
	if w := send(retellfake.Sign(testKey, body, now)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"shipped"`) {
		t.Fatalf("a signed request with a Bearer header: %d %s, want 200", w.Code, w.Body)
	}
	if runs := rec.all(); len(runs) != 1 || runs[0].tenant != fx.TenantA {
		t.Fatalf("runs = %+v", runs)
	}
	if w := send(""); w.Code != http.StatusBadRequest {
		t.Fatalf("a request with no signature: %d %s, want 400", w.Code, w.Body)
	}
}
