package auth

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// noEnv is a settings lookup for a machine without environment variables.
func noEnv(string) (string, bool) { return "", false }

// withEnv replaces the environment that New reads, so tests do not depend on the machine.
func withEnv(env map[string]string) Option {
	return func(o *options) {
		o.lookup = func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	}
}

var t0 = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

func TestResolveRates(t *testing.T) {
	t.Parallel()
	settings := func(m map[string]string) rateSettings {
		s, err := loadRateSettings(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		rates, clients, err := resolveRates(RateLimits{}, settings(nil))
		if err != nil {
			t.Fatal(err)
		}
		if rates[classLogin] != (Limit{20, 3 * time.Second, false}) || rates[classRegister] != (Limit{20, 20 * time.Second, false}) ||
			rates[classResetRequest] != (Limit{10, 30 * time.Second, false}) || rates[classResetConfirm] != (Limit{10, 30 * time.Second, false}) ||
			rates[classOIDCCallback] != (Limit{100, time.Second, false}) || clients.clients != 65536 {
			t.Errorf("rates = %+v, clients %d", rates, clients.clients)
		}
	})
	t.Run("environment beats default, option beats environment", func(t *testing.T) {
		t.Parallel()
		env := settings(map[string]string{"AUTH_RATE_LIMIT_LOGIN": "burst=5,every=1s", "AUTH_RATE_LIMIT_REGISTER": "burst=7", "AUTH_RATE_LIMIT_CLIENTS": "2048"})
		rates, clients, err := resolveRates(RateLimits{Login: Limit{Burst: 9}}, env)
		if err != nil {
			t.Fatal(err)
		}
		if rates[classLogin] != (Limit{9, time.Second, false}) {
			t.Errorf("login = %+v, want burst 9 from the option and every 1s from the environment", rates[classLogin])
		}
		if rates[classRegister] != (Limit{7, 20 * time.Second, false}) || clients.clients != 2048 {
			t.Errorf("register = %+v, clients %d", rates[classRegister], clients.clients)
		}
		_, clients, _ = resolveRates(RateLimits{Clients: 4096}, env)
		if clients.clients != 4096 {
			t.Errorf("clients = %d, want the option 4096", clients.clients)
		}
	})
	t.Run("AUTH_RATE_LIMIT=off", func(t *testing.T) {
		t.Parallel()
		env := settings(map[string]string{"AUTH_RATE_LIMIT": "off", "AUTH_RATE_LIMIT_LOGIN": "burst=5"})
		rates, _, err := resolveRates(RateLimits{Register: Limit{Burst: 3}}, env)
		if err != nil {
			t.Fatal(err)
		}
		for c, l := range rates {
			// The option for register turns that class on again. The others stay off.
			if want := limitClass(c) != classRegister; l.Off != want {
				t.Errorf("%s: Off = %v, want %v", classes[c].name, l.Off, want)
			}
		}
	})
	t.Run("option turns a class off", func(t *testing.T) {
		t.Parallel()
		rates, _, err := resolveRates(RateLimits{Login: Limit{Off: true}}, settings(nil))
		if err != nil || !rates[classLogin].Off || rates[classRegister].Off {
			t.Errorf("rates = %+v, %v", rates, err)
		}
	})
	t.Run("errors name the setting and end with a Try line", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			env  map[string]string
			opt  RateLimits
			want string
		}{
			{map[string]string{"AUTH_RATE_LIMIT_LOGIN": "burst=0"}, RateLimits{}, `AUTH_RATE_LIMIT_LOGIN "burst=0" is not valid`},
			{map[string]string{"AUTH_RATE_LIMIT": "maybe"}, RateLimits{}, `AUTH_RATE_LIMIT "maybe"`},
			{map[string]string{"AUTH_RATE_LIMIT_CLIENTS": "5"}, RateLimits{}, "AUTH_RATE_LIMIT_CLIENTS"},
			{nil, RateLimits{Login: Limit{Burst: -1}}, "negative"},
			{nil, RateLimits{Clients: 3}, "Clients"},
			{map[string]string{"AUTH_RATE_LIMIT_LOGIN": "burst=10000,every=24h"}, RateLimits{}, "at most"},
		} {
			_, _, err := resolveRates(tc.opt, settings(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Errorf("%v %+v: error = %v, want %q and a Try line", tc.env, tc.opt, err, tc.want)
			}
		}
	})
}

// lazyPool returns a pool that never connects. The tests that use it do not reach the store.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://localhost/unused")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// limitApp is an Auth with stub handlers on every limited route, behind Middleware.
// No request reaches a database.
func limitApp(t *testing.T, opts ...Option) (*Auth, http.Handler, *clock) {
	t.Helper()
	c := &clock{now: t0}
	base := []Option{WithSecureCookie(false), withEnv(nil), func(o *options) { o.params = testParams; o.now = c.Now; o.cleanup = 0 }}
	a, err := New(lazyPool(t), append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux := http.NewServeMux()
	mux.Handle("POST "+pathRegister, ok)
	mux.Handle("POST "+pathLogin, ok)
	mux.Handle("POST "+pathResetRequest, ok)
	mux.Handle("POST "+pathResetConfirm, ok)
	mux.Handle("POST "+pathInviteLookup, ok)
	mux.Handle("POST "+pathInviteAccept, ok)
	mux.Handle(patternOIDCCallback, ok)
	mux.Handle("GET /api/auth/oidc/{provider}/start", ok)
	mux.Handle("GET /api/session", ok)
	return a, a.Middleware()(mux), c
}

func send(t *testing.T, h http.Handler, method, path, remote string, xff ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "http://api.test"+path, nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestRateLimitMiddleware(t *testing.T) {
	t.Parallel()
	tight := WithRateLimits(RateLimits{
		Login: Limit{Burst: 2, Every: time.Hour}, Register: Limit{Burst: 3, Every: time.Hour},
		ResetRequest: Limit{Burst: 2, Every: time.Hour}, ResetConfirm: Limit{Burst: 2, Every: time.Hour},
		OIDCCallback: Limit{Burst: 2, Every: time.Hour},
	})
	_, h, clk := limitApp(t, tight)
	const proxy = "172.18.0.4:5000"

	t.Run("429 body and headers", func(t *testing.T) {
		for range 2 {
			if rec := send(t, h, "POST", pathLogin, proxy, "198.51.100.7"); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d, want 204", rec.Code)
			}
		}
		rec := send(t, h, "POST", pathLogin, proxy, "198.51.100.7")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "3600" {
			t.Errorf("Retry-After = %q, want 3600", got)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q", got)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Too many sign-in attempts from your network. Try again in 3600 seconds.") || strings.Contains(body, "198.51.100.7") {
			t.Errorf("body = %s", body)
		}
	})
	t.Run("another client is not affected", func(t *testing.T) {
		if rec := send(t, h, "POST", pathLogin, proxy, "198.51.100.8"); rec.Code != http.StatusNoContent {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("a forged left entry does not change the client", func(t *testing.T) {
		if rec := send(t, h, "POST", pathLogin, proxy, "10.0.0.9, 198.51.100.7"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
		if rec := send(t, h, "POST", pathLogin, proxy, "198.51.100.200, 198.51.100.7"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429: the left entry chose a new bucket", rec.Code)
		}
	})
	t.Run("a direct client cannot choose its key", func(t *testing.T) {
		for range 2 {
			send(t, h, "POST", pathLogin, "203.0.113.5:4000", "10.0.0.1")
		}
		if rec := send(t, h, "POST", pathLogin, "203.0.113.5:4000", "198.51.100.77"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
	})
	t.Run("loopback without a header is never limited", func(t *testing.T) {
		for range 100 {
			if rec := send(t, h, "POST", pathLogin, "127.0.0.1:5000"); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d", rec.Code)
			}
		}
	})
	t.Run("a proxy without a client address shares one large bucket", func(t *testing.T) {
		passes := 0
		for range 80 {
			if send(t, h, "POST", pathResetConfirm, proxy).Code == http.StatusNoContent {
				passes++
			}
		}
		if passes != 50 {
			t.Fatalf("%d requests passed, want the infrastructure burst 50", passes)
		}
	})
	t.Run("classes are separate", func(t *testing.T) {
		for _, path := range []string{pathRegister, pathResetRequest, pathResetConfirm} {
			if rec := send(t, h, "POST", path, proxy, "198.51.100.7"); rec.Code != http.StatusNoContent {
				t.Fatalf("%s: status %d: another class used the budget", path, rec.Code)
			}
		}
		// reset/request and reset/confirm do not share a bucket.
		send(t, h, "POST", pathResetRequest, proxy, "198.51.100.7")
		if rec := send(t, h, "POST", pathResetRequest, proxy, "198.51.100.7"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("reset request: status %d, want 429", rec.Code)
		}
		if rec := send(t, h, "POST", pathResetConfirm, proxy, "198.51.100.7"); rec.Code != http.StatusNoContent {
			t.Fatalf("reset confirm: status %d, want 204", rec.Code)
		}
	})
	t.Run("routes without a limit", func(t *testing.T) {
		for range 20 {
			for _, path := range []string{"/api/session", "/api/auth/oidc/google/start"} {
				if rec := send(t, h, "GET", path, proxy, "198.51.100.7"); rec.Code != http.StatusNoContent {
					t.Fatalf("%s: status %d", path, rec.Code)
				}
			}
		}
	})
	t.Run("OIDC callback redirects to the login page", func(t *testing.T) {
		path := "/api/auth/oidc/google/callback?code=x&state=y"
		for range 2 {
			if rec := send(t, h, "GET", path, proxy, "198.51.100.9"); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d", rec.Code)
			}
		}
		rec := send(t, h, "GET", path, proxy, "198.51.100.9")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?error=rate_limited" || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("status %d, Location %q, Retry-After %q", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Retry-After"))
		}
	})
	t.Run("a token returns after Every", func(t *testing.T) {
		clk.Add(time.Hour)
		if rec := send(t, h, "POST", pathLogin, proxy, "198.51.100.7"); rec.Code != http.StatusNoContent {
			t.Fatalf("status %d", rec.Code)
		}
	})
}

func TestRateLimitWithoutLimiter(t *testing.T) {
	t.Parallel()
	_, h, _ := limitApp(t, withEnv(map[string]string{"AUTH_RATE_LIMIT": "off"}))
	for range 100 {
		if rec := send(t, h, "POST", pathLogin, "203.0.113.5:4000"); rec.Code != http.StatusNoContent {
			t.Fatalf("status %d", rec.Code)
		}
	}
	// A code option wins over the environment.
	_, h, _ = limitApp(t, withEnv(map[string]string{"AUTH_RATE_LIMIT": "off"}), WithRateLimits(RateLimits{Login: Limit{Burst: 1, Every: time.Hour}}))
	send(t, h, "POST", pathLogin, "203.0.113.5:4000")
	if rec := send(t, h, "POST", pathLogin, "203.0.113.5:4000"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if rec := send(t, h, "POST", pathRegister, "203.0.113.5:4000"); rec.Code != http.StatusNoContent {
		t.Fatalf("register status %d: the class stays off", rec.Code)
	}
}

func TestRateLimitTrustedProxies(t *testing.T) {
	t.Parallel()
	limit := WithRateLimits(RateLimits{Login: Limit{Burst: 1, Every: time.Hour}})
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		_, h, _ := limitApp(t, limit, WithTrustedProxies("none"))
		send(t, h, "POST", pathLogin, "127.0.0.1:1")
		if rec := send(t, h, "POST", pathLogin, "127.0.0.1:1"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d: none must limit loopback", rec.Code)
		}
	})
	t.Run("from the environment", func(t *testing.T) {
		t.Parallel()
		_, h, _ := limitApp(t, limit, withEnv(map[string]string{"AUTH_TRUSTED_PROXIES": "172.18.0.0/16"}))
		send(t, h, "POST", pathLogin, "172.18.0.4:1", "198.51.100.1")
		if rec := send(t, h, "POST", pathLogin, "172.18.0.9:1", "198.51.100.1"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
		// 10.0.0.2 is not trusted here, so it is a direct client and its header is ignored.
		send(t, h, "POST", pathLogin, "10.0.0.2:1", "198.51.100.1")
		if rec := send(t, h, "POST", pathLogin, "10.0.0.2:1", "198.51.100.2"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
	})
	t.Run("option beats environment", func(t *testing.T) {
		t.Parallel()
		_, h, _ := limitApp(t, limit, withEnv(map[string]string{"AUTH_TRUSTED_PROXIES": "none"}), WithTrustedProxies("loopback"))
		for range 5 {
			if rec := send(t, h, "POST", pathLogin, "127.0.0.1:1"); rec.Code != http.StatusNoContent {
				t.Fatalf("status %d", rec.Code)
			}
		}
	})
	t.Run("invalid item", func(t *testing.T) {
		t.Parallel()
		_, err := New(lazyPool(t), withEnv(map[string]string{"AUTH_TRUSTED_PROXIES": "private,10.0.0.0/33"}))
		if err == nil || !strings.Contains(err.Error(), "10.0.0.0/33") || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestNewRateLimitErrors(t *testing.T) {
	t.Parallel()
	for _, env := range []map[string]string{
		{"AUTH_RATE_LIMIT_LOGIN": "burst=0"},
		{"AUTH_RATE_LIMIT": "perhaps"},
		{"AUTH_RATE_LIMIT_CLIENTS": "many"},
	} {
		a, err := New(lazyPool(t), withEnv(env))
		if err == nil {
			_ = a.Close(context.Background())
			t.Errorf("%v: New succeeded", env)
		} else if !strings.HasPrefix(err.Error(), "auth: cannot start: ") || !strings.Contains(err.Error(), "\nTry: ") {
			t.Errorf("%v: error = %q", env, err)
		}
	}
}

func TestRateLimitReplicas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		replicas string
		burst    int
		every    time.Duration
	}{
		{"", 5, time.Second},
		{"1", 5, time.Second},
		{"2", 3, 2 * time.Second},
		{"64", 1, 64 * time.Second},
	} {
		t.Run("replicas="+tc.replicas, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{}
			if tc.replicas != "" {
				env["SPINUP_API_REPLICAS"] = tc.replicas
			}
			limit := Limit{Burst: 5, Every: time.Second}
			_, h, clk := limitApp(t, withEnv(env), WithRateLimits(RateLimits{
				Login: limit, Register: limit, ResetRequest: limit, ResetConfirm: limit, OIDCCallback: limit,
			}))
			for _, route := range []struct{ method, path string }{
				{"POST", pathLogin}, {"POST", pathRegister}, {"POST", pathResetRequest}, {"POST", pathResetConfirm},
				{"POST", pathInviteLookup}, {"POST", pathInviteAccept}, {"GET", "/api/auth/oidc/example/callback"},
			} {
				t.Run(route.path, func(t *testing.T) {
					const peer = "192.0.2.17:4000"
					// Start with full buckets, including the shared invitation class.
					clk.Add(24 * time.Hour)
					for i := range tc.burst {
						if rec := send(t, h, route.method, route.path, peer); rec.Code != http.StatusNoContent {
							t.Fatalf("request %d: status %d, want 204", i+1, rec.Code)
						}
					}
					refused := http.StatusTooManyRequests
					if route.method == "GET" {
						refused = http.StatusSeeOther
					}
					if rec := send(t, h, route.method, route.path, peer); rec.Code != refused {
						t.Fatalf("status %d after burst, want %d", rec.Code, refused)
					}
					clk.Add(tc.every - time.Millisecond)
					if rec := send(t, h, route.method, route.path, peer); rec.Code != refused {
						t.Fatalf("status %d before refill, want %d", rec.Code, refused)
					}
					clk.Add(time.Millisecond)
					if rec := send(t, h, route.method, route.path, peer); rec.Code != http.StatusNoContent {
						t.Fatalf("status %d after refill, want 204", rec.Code)
					}
					if rec := send(t, h, route.method, route.path, peer); rec.Code != refused {
						t.Fatalf("status %d after one token, want %d", rec.Code, refused)
					}
				})
			}
		})
	}
}

func TestRateLimitInfrastructureReplicas(t *testing.T) {
	t.Parallel()
	_, h, clk := limitApp(t, withEnv(map[string]string{"SPINUP_API_REPLICAS": "2"}))
	const path = "/api/auth/oidc/example/callback"
	const peer = "10.0.0.2:4000"
	for i := range 100 {
		if rec := send(t, h, "GET", path, peer); rec.Code != http.StatusNoContent {
			t.Fatalf("request %d: status %d, want 204", i+1, rec.Code)
		}
	}
	if rec := send(t, h, "GET", path, peer); rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d after infrastructure burst, want 303", rec.Code)
	}
	clk.Add(99 * time.Millisecond)
	if rec := send(t, h, "GET", path, peer); rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d before infrastructure refill, want 303", rec.Code)
	}
	clk.Add(time.Millisecond)
	if rec := send(t, h, "GET", path, peer); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d after infrastructure refill, want 204", rec.Code)
	}
	if rec := send(t, h, "GET", path, peer); rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d after one infrastructure token, want 303", rec.Code)
	}
}

func TestNewRejectsInvalidReplicas(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "0", "-1", "65", "many", "1.5", "999999999999999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			a, err := New(lazyPool(t), withEnv(map[string]string{
				"SPINUP_API_REPLICAS": value, "AUTH_RATE_LIMIT": "off",
			}), func(o *options) { o.params = testParams; o.cleanup = 0 })
			if err == nil {
				_ = a.Close(t.Context())
				t.Fatal("New accepted an invalid replica count")
			}
			if !strings.Contains(err.Error(), "SPINUP_API_REPLICAS") || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("error = %q, want the variable and a Try line", err)
			}
		})
	}
}

func TestRateLimitSweepAndLog(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) }), nil))
	a, h, clk := limitApp(t, WithLogger(logger), WithRateLimits(RateLimits{Login: Limit{Burst: 1, Every: time.Minute}}),
		func(o *options) { o.sweep = 5 * time.Millisecond })
	send(t, h, "POST", pathLogin, "203.0.113.5:4000")
	send(t, h, "POST", pathLogin, "203.0.113.5:4000") // refused
	clk.Add(10 * time.Minute)
	// The sweep resets the counters before it writes the log line, so wait for the line too.
	logged := func() string { mu.Lock(); defer mu.Unlock(); return logs.String() }
	deadline := time.Now().Add(5 * time.Second)
	for a.limits.Size() != 0 || a.limits.rejected[classLogin].Load() != 0 || !strings.Contains(logged(), "rate limited requests") {
		if time.Now().After(deadline) {
			t.Fatalf("the sweep did not run: %d entries, %d refusals, log %q", a.limits.Size(), a.limits.rejected[classLogin].Load(), logged())
		}
		time.Sleep(5 * time.Millisecond)
	}
	out := logged()
	if !strings.Contains(out, "rate limited requests in the last minute") || !strings.Contains(out, "login=1") || !strings.Contains(out, "try=") {
		t.Errorf("log = %q", out)
	}
	if strings.Contains(out, "203.0.113.5") {
		t.Errorf("the log has a client address: %q", out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestRateLimitWarnsOnceForInfrastructure(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) }), nil))
	_, h, _ := limitApp(t, WithLogger(logger))
	for range 5 {
		send(t, h, "POST", pathLogin, "172.18.0.4:5000")
	}
	mu.Lock()
	defer mu.Unlock()
	if n := strings.Count(logs.String(), "share one rate limit"); n != 1 {
		t.Errorf("%d warnings, want 1: %q", n, logs.String())
	}
	if strings.Contains(logs.String(), "172.18.0.4") {
		t.Errorf("the log has an address: %q", logs.String())
	}
}

func TestRateLimitHandlers(t *testing.T) {
	t.Parallel()
	const peer = "192.0.2.1:1234"
	t.Run("login 429 reaches no query", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, withEnv(nil), WithRateLimits(RateLimits{Login: Limit{Burst: 2, Every: time.Hour}}))
		for i := range 2 {
			rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, body: creds(fmt.Sprintf("user%d@example.com", i), goodPassword)})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("login %d: status %d", i, rec.Code)
			}
		}
		var rows int
		count := func() int {
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM login_attempts`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		before := count()
		acquires := f.pool.Stat().AcquireCount()
		// A bogus session cookie must not cost a store lookup either.
		for range 20 {
			rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, cookie: "bogus", body: creds("user9@example.com", goodPassword)})
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "3600" {
				t.Fatalf("status %d, Retry-After %q, want 429 and 3600", rec.Code, rec.Header().Get("Retry-After"))
			}
		}
		if got := f.pool.Stat().AcquireCount() - acquires; got != 0 {
			t.Errorf("the refused requests acquired %d connections, want 0", got)
		}
		if after := count(); after != before {
			t.Errorf("login_attempts rows %d -> %d: a refused request reached the lockout", before, after)
		}
		other := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: "192.0.2.9:1", body: creds("user9@example.com", goodPassword)})
		if other.Code != http.StatusUnauthorized {
			t.Errorf("another client: status %d, want 401", other.Code)
		}
	})
	t.Run("a 503 from the hash queue gives the token back", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, withEnv(nil), WithHashLimits(1, 0, time.Minute), WithRateLimits(RateLimits{Login: Limit{Burst: 1, Every: time.Hour}}))
		f.auth.slots.admitted <- struct{}{} // the only place is taken
		for i := range 3 {
			rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, body: creds("busy@example.com", goodPassword)})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("request %d: status %d, want 503", i, rec.Code)
			}
		}
		<-f.auth.slots.admitted
		if rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, body: creds("busy@example.com", goodPassword)}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", rec.Code)
		}
		if rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, body: creds("busy@example.com", goodPassword)}); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", rec.Code)
		}
	})
	t.Run("register has its own bucket", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, withEnv(nil), WithRateLimits(RateLimits{Register: Limit{Burst: 1, Every: time.Hour}}))
		if rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/register", remote: peer, body: creds("one@example.com", goodPassword)}); rec.Code != http.StatusCreated {
			t.Fatalf("status %d", rec.Code)
		}
		rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/register", remote: peer, body: creds("two@example.com", goodPassword)})
		if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "sign-up attempts") {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if rec := f.do(t, request{method: http.MethodPost, path: "/api/auth/login", remote: peer, body: creds("one@example.com", goodPassword)}); rec.Code != http.StatusOK {
			t.Fatalf("login status %d", rec.Code)
		}
	})
}
