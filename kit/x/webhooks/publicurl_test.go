package webhooks_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// TestPublicURL follows ADR 0050 sections 2.2, 2.4, and 15.1.
func TestPublicURL(t *testing.T) {
	t.Parallel()
	const origin = "https://hooks.example.com"
	get := func(t *testing.T, target string) *http.Request {
		return httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, nil)
	}
	cases := []struct {
		name, origin, target, want string
		header                     map[string]string
	}{
		{name: "local address with a query", origin: origin, target: "http://127.0.0.1:8080/api/webhooks/example?a=1&b=2",
			want: origin + "/api/webhooks/example?a=1&b=2"},
		{name: "no query", origin: origin, target: "http://127.0.0.1:8080/api/webhooks/example",
			want: origin + "/api/webhooks/example"},
		{name: "empty query", origin: origin, target: "/api/webhooks/example?",
			want: origin + "/api/webhooks/example"},
		{name: "headers change nothing", origin: origin, target: "http://127.0.0.1:8080/api/webhooks/example?a=1",
			header: map[string]string{
				"Host":              "attacker.example.net",
				"X-Forwarded-Host":  "attacker.example.net",
				"X-Forwarded-Proto": "http",
				"Forwarded":         "host=attacker.example.net;proto=http",
			},
			want: origin + "/api/webhooks/example?a=1"},
		{name: "escaped path stays", origin: origin, target: "/api/webhooks/a%2Fb",
			want: origin + "/api/webhooks/a%2Fb"},
		{name: "query is not encoded again", origin: origin, target: "/api/webhooks/example?q=a%20b+c&r=%2F",
			want: origin + "/api/webhooks/example?q=a%20b+c&r=%2F"},
		{name: "origin with a trailing slash", origin: origin + "/", target: "/api/webhooks/example?a=1",
			want: origin + "/api/webhooks/example?a=1"},
		{name: "empty origin", origin: "", target: "/api/webhooks/example?a=1", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := get(t, c.target)
			for k, v := range c.header {
				if k == "Host" {
					r.Host = v
				}
				r.Header.Set(k, v)
			}
			if got := webhooks.PublicURL(c.origin, r); got != c.want {
				t.Errorf("PublicURL(%q, %s) = %q, want %q", c.origin, c.target, got, c.want)
			}
		})
	}
}

// recorder is a test source that records each Request that it gets.
type recorder struct {
	webhooks.Source
	mu   sync.Mutex
	reqs []webhooks.Request
	fail bool
}

func (s *recorder) Verify(req webhooks.Request) error {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	fail := s.fail
	s.mu.Unlock()
	if fail {
		return webhooks.ErrSignature
	}
	return s.Source.Verify(req)
}

func (s *recorder) last(t *testing.T) webhooks.Request {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reqs) == 0 {
		t.Fatal("the source got no request")
	}
	return s.reqs[len(s.reqs)-1]
}

// TestHandlerSetsURL shows that the handler gives the public URL to the source
// before any database call (ADR 0050 section 2.3).
func TestHandlerSetsURL(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	src := &recorder{Source: webhookstest.Source(testSource, testSecret)}
	const origin = "https://hooks.example.test"
	f := newFixture(t, pool, webhooks.Binding{Source: src, Default: handled(&calls{})}, webhooks.WithOrigin(origin))
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, f.m)

	send := func(b []byte) (*httptest.ResponseRecorder, *http.Request) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/api/webhooks/"+testSource+"?a=1&b=x%20y", bytes.NewReader(b))
		r.Header.Set(webhookstest.Header, webhookstest.Sign(testSecret, b))
		r.Header.Set("X-Forwarded-Host", "attacker.example.net")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w, r
	}
	want := origin + "/api/webhooks/" + testSource + "?a=1&b=x%20y"

	// A refused signature stops the request before the store. The source still got the URL.
	src.fail = true
	w, r := send(body("item_created", "evt_1"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("refused request: %d %s", w.Code, w.Body)
	}
	if got := src.last(t).URL; got != want || got != webhooks.PublicURL(origin, r) {
		t.Fatalf("Request.URL = %q, want %q", got, want)
	}
	if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 0 {
		t.Fatalf("events after a refused request = %d, want 0", n)
	}

	src.mu.Lock()
	src.fail = false
	src.mu.Unlock()
	w, _ = send(body("item_created", "evt_2"))
	if w.Code != http.StatusNoContent {
		t.Fatalf("signed request: %d %s", w.Code, w.Body)
	}
	if got := src.last(t).URL; got != want {
		t.Fatalf("Request.URL = %q, want %q", got, want)
	}
}

// TestHandlerNoOrigin shows that a module with no origin gives an empty URL (ADR 0050 section 2.1).
func TestHandlerNoOrigin(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	src := &recorder{Source: webhookstest.Source(testSource, testSecret), fail: true}
	f := newFixture(t, pool, webhooks.Binding{Source: src, Default: handled(&calls{})}, webhooks.WithOrigin(""))
	if w := f.post(body("item_created", "evt_1")); w.Code != http.StatusBadRequest {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	if got := src.last(t).URL; got != "" {
		t.Fatalf("Request.URL = %q, want empty", got)
	}
}
