package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

func fixedPublicClock() Option {
	return func(a *App) { a.publicNow = func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) } }
}

func limitRequest(t *testing.T, a *App, path, client string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example.com"+path, body)
	r.RemoteAddr = client
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

type unreadPublicBody struct{ t *testing.T }

func (b unreadPublicBody) Read([]byte) (int, error) {
	b.t.Error("refused request read its body")
	return 0, io.EOF
}

func checkPublicProblem(t *testing.T, w *httptest.ResponseRecorder, status int, suffix string) {
	t.Helper()
	var p httpx.Problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if w.Code != status || p.Status != status || !strings.HasSuffix(p.Type, suffix) {
		t.Fatalf("problem = %d %+v", w.Code, p)
	}
	if w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("headers = %v", w.Header())
	}
	for _, value := range []string{"127.0.0.1", "public", "webhook", "secret-key"} {
		if suffix == "rate_limited" && strings.Contains(w.Body.String(), value) {
			t.Fatalf("problem contains %q: %s", value, w.Body)
		}
	}
}

func TestPublicDefaultLimit(t *testing.T) {
	calls := 0
	a := New(WithLogger(discardLogger()), fixedPublicClock(), WithPublicTrustedProxies("none"),
		WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if CountPublicFailure(r) {
				t.Error("ordinary class counted a failure")
			}
			w.WriteHeader(http.StatusNoContent)
		}), PublicMaxBody(1)))
	for i := range 60 {
		if w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil); w.Code != 204 {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", unreadPublicBody{t})
	checkPublicProblem(t, w, 429, "rate_limited")
	if w.Header().Get("Retry-After") != "1" || calls != 60 {
		t.Fatalf("retry=%s calls=%d", w.Header().Get("Retry-After"), calls)
	}
	if w := limitRequest(t, a, "/api/form", "127.0.0.2:1234", nil); w.Code != 204 {
		t.Fatalf("other client: %d", w.Code)
	}
	if CountPublicFailure(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example.com/api/form", nil)) {
		t.Fatal("unwrapped request counted a failure")
	}
}

func TestPublicFailuresOnly(t *testing.T) {
	a := New(WithLogger(discardLogger()), fixedPublicClock(), WithPublicTrustedProxies("none"),
		WithPublicRoute("POST /api/hooks", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("fail") && CountPublicFailure(r) {
				WritePublicRateLimited(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}), PublicRateLimit("webhook")))
	for range 1000 {
		if w := limitRequest(t, a, "/api/hooks", "127.0.0.1:1234", nil); w.Code != 204 {
			t.Fatalf("valid: %d", w.Code)
		}
	}
	for range 20 {
		if w := limitRequest(t, a, "/api/hooks?fail", "127.0.0.1:1234", nil); w.Code != 204 {
			t.Fatalf("failure: %d", w.Code)
		}
	}
	checkPublicProblem(t, limitRequest(t, a, "/api/hooks?fail", "127.0.0.1:1234", nil), 429, "rate_limited")
	if w := limitRequest(t, a, "/api/hooks", "127.0.0.1:1234", nil); w.Code != 204 {
		t.Fatalf("valid after failures: %d", w.Code)
	}
	if w := limitRequest(t, a, "/api/hooks?fail", "127.0.0.2:1234", nil); w.Code != 204 {
		t.Fatalf("other client: %d", w.Code)
	}
}

func TestPublicLimitOff(t *testing.T) {
	for _, mode := range []string{"route", "environment", "class"} {
		t.Run(mode, func(t *testing.T) {
			opts := []PublicOption{}
			all := []Option{WithLogger(discardLogger()), fixedPublicClock(), WithPublicTrustedProxies("none")}
			switch mode {
			case "route":
				opts = append(opts, NoPublicRateLimit())
			case "environment":
				t.Setenv("PUBLIC_RATE_LIMIT", "off")
			case "class":
				all = append(all, WithPublicLimit("public", PublicLimit{Off: true}))
			}
			all = append(all, WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), opts...))
			a := New(all...)
			for range 100 {
				if w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil); w.Code != 204 {
					t.Fatalf("status=%d", w.Code)
				}
			}
		})
	}
}

type blockedPublicBody struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func (b blockedPublicBody) Read([]byte) (int, error) {
	b.entered <- struct{}{}
	<-b.release
	return 0, io.EOF
}

func TestPublicMaxInFlight(t *testing.T) {
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	defer close(release)
	a := New(WithLogger(discardLogger()), fixedPublicClock(), WithPublicMaxInFlight(4), WithPublicTrustedProxies("none"),
		WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusNoContent)
		}), NoPublicRateLimit()))
	done := make(chan int, 4)
	for range 4 {
		go func() {
			w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", blockedPublicBody{entered, release})
			done <- w.Code
		}()
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("body did not enter")
		}
	}
	w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", unreadPublicBody{t})
	checkPublicProblem(t, w, 503, "public_busy")
	if w.Header().Get("Retry-After") != "1" {
		t.Fatal(w.Header())
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://app.example.com/healthz", nil)
	normal := httptest.NewRecorder()
	a.Handler().ServeHTTP(normal, r)
	if normal.Code != 200 {
		t.Fatalf("normal: %d", normal.Code)
	}
	release <- struct{}{}
	if code := <-done; code != 204 {
		t.Fatalf("released: %d", code)
	}
	if w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil); w.Code != 204 {
		t.Fatalf("free slot: %d", w.Code)
	}
	for range 3 {
		release <- struct{}{}
		<-done
	}
}

func TestPublicInvalidEnvironment(t *testing.T) {
	for name, values := range map[string][]string{
		"PUBLIC_RATE_LIMIT": {"bad", "0", "-1", "true", "false", "1", "", "ON", " off "}, "PUBLIC_RATE_LIMIT_PUBLIC": {"bad", "burst=0", "burst=10001", "every=0s", "every=25h", "burst=2,burst=3"},
		"PUBLIC_RATE_LIMIT_CLIENTS": {"bad", "0", "1023", "4194305"}, "PUBLIC_MAX_IN_FLIGHT": {"bad", "0", "4097", "-1"},
		"SPINUP_API_REPLICAS": {"bad", "0", "65"}, "AUTH_TRUSTED_PROXIES": {"bad"},
	} {
		for _, value := range values {
			t.Run(name+"/"+value, func(t *testing.T) {
				t.Setenv(name, value)
				defer func() {
					v := recover()
					if v == nil || !strings.Contains(fmt.Sprint(v), name) || !strings.Contains(fmt.Sprint(v), "\nTry: ") {
						t.Errorf("panic=%v", v)
					}
				}()
				New(WithLogger(discardLogger()))
			})
		}
	}
}

func TestPublicCustomClassAndPrecedence(t *testing.T) {
	t.Setenv("PUBLIC_RATE_LIMIT", "off")
	t.Setenv("PUBLIC_RATE_LIMIT_FORM", "burst=3,every=1h")
	t.Setenv("PUBLIC_MAX_IN_FLIGHT", "bad")
	a := New(WithLogger(discardLogger()), fixedPublicClock(), WithPublicMaxInFlight(4), WithPublicTrustedProxies("none"), WithPublicLimit("form", PublicLimit{Burst: 2, Every: time.Hour}),
		WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), PublicRateLimit("form")))
	for range 2 {
		if w := limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil); w.Code != 204 {
			t.Fatal(w.Code)
		}
	}
	checkPublicProblem(t, limitRequest(t, a, "/api/form", "127.0.0.1:1234", nil), 429, "rate_limited")
}

func TestMain(m *testing.M) {
	if os.Getenv("SPINUP_PUBLIC_TEST_CHILD") == "1" {
		var lc net.ListenConfig
		listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		a := New(WithLogger(discardLogger()), WithPublicRoute("POST /api/form", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })),
			WithPublicRoute("POST /api/single", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), PublicRateLimit("single")))
		fmt.Println(listener.Addr().String())
		if err := a.serveListener(context.Background(), listener); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPublicTwoProcesses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var urls []string
	for range 2 {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "SPINUP_PUBLIC_TEST_CHILD=1", "SPINUP_API_REPLICAS=2", "PUBLIC_RATE_LIMIT=on", "PUBLIC_RATE_LIMIT_PUBLIC=burst=10,every=1h", "AUTH_TRUSTED_PROXIES=none")
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		ready := make(chan string, 1)
		go func() {
			scanner := bufio.NewScanner(out)
			if scanner.Scan() {
				ready <- scanner.Text()
			} else {
				ready <- ""
			}
		}()
		select {
		case addr := <-ready:
			if addr == "" {
				t.Fatal("child has no address")
			}
			urls = append(urls, "http://"+addr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	send := func(url string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("status=%d want=%d", res.StatusCode, want)
		}
	}
	for i := range 10 {
		send(urls[i%2]+"/api/form", 204)
	}
	for _, url := range urls {
		send(url+"/api/form", 429)
	}
	for range 5 {
		send(urls[0]+"/api/single", 204)
	}
	send(urls[0]+"/api/single", 429)
}

func TestPublicClockAndClassBuckets(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	a := New(WithLogger(discardLogger()), func(a *App) { a.publicNow = func() time.Time { return now } }, WithPublicTrustedProxies("none"), WithPublicLimit("public", PublicLimit{Burst: 1, Every: 1500 * time.Millisecond}),
		WithPublicRoute("POST /api/first", handler, PublicRateLimit("form")),
		WithPublicRoute("POST /api/second", handler, PublicRateLimit("form")),
		WithPublicRoute("POST /api/other", handler, PublicRateLimit("other")))
	if w := limitRequest(t, a, "/api/first", "127.0.0.1:1234", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	w := limitRequest(t, a, "/api/second", "127.0.0.1:1234", unreadPublicBody{t})
	checkPublicProblem(t, w, 429, "rate_limited")
	if w.Header().Get("Retry-After") != "2" {
		t.Fatal(w.Header())
	}
	if w := limitRequest(t, a, "/api/other", "127.0.0.1:1234", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
	now = now.Add(1500 * time.Millisecond)
	if w := limitRequest(t, a, "/api/second", "127.0.0.1:1234", nil); w.Code != 204 {
		t.Fatal(w.Code)
	}
}
