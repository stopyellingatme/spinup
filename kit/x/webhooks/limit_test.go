package webhooks_test

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

func TestPublicFailureLimitStoresValidEvents(t *testing.T) {
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Handlers: map[string]webhooks.Handler{"item_created": handled(&calls{})}})
	a := app.New(app.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), app.WithPublicTrustedProxies("none"), app.WithPublicLimit("webhook", app.PublicLimit{Burst: 20, Every: time.Hour, FailuresOnly: true}),
		app.WithPublicRoute(webhooks.Pattern, f.m, app.PublicMaxBody(f.m.MaxBody()), app.PublicRateLimit("webhook")))
	send := func(b []byte, signature string, want int) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example.com/api/webhooks/"+testSource, bytes.NewReader(b))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Test-Signature", signature)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status=%d want=%d: %s", w.Code, want, w.Body)
		}
	}
	invalid := body("item_created", "invalid")
	for range 20 {
		send(invalid, "bad", 400)
	}
	send(invalid, "bad", 429)
	for i := range 500 {
		b := body("item_created", fmt.Sprintf("event_%d", i))
		send(b, webhookstest.Sign(testSecret, b), 204)
	}
	if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 500 {
		t.Fatalf("events=%d", n)
	}
	if n := jobCount(t, pool); n != 500 {
		t.Fatalf("jobs=%d", n)
	}
	a = app.New(app.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), app.WithPublicTrustedProxies("none"),
		app.WithPublicLimit("webhook", app.PublicLimit{Burst: 20, Every: time.Hour, FailuresOnly: true}),
		app.WithPublicRoute(webhooks.Pattern, f.m, app.PublicMaxBody(f.m.MaxBody()), app.PublicRateLimit("webhook")))
	b := []byte(`{"unreadable":true}`)
	send(b, webhookstest.Sign(testSecret, b), 204)
	for range 20 {
		send(invalid, "bad", 400)
	}
	send(invalid, "bad", 429)
	if n := count(t, pool, `SELECT count(*) FROM webhook_events WHERE last_error_code = 'meta_error' AND status = 'failed'`); n != 1 {
		t.Fatalf("meta errors=%d", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 501 {
		t.Fatalf("events=%d", n)
	}
}

type failedBody struct{}

func (failedBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestPublicFailureKinds(t *testing.T) {
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{MaxBody: 1024})
	for _, kind := range []string{"unknown", "large", "read"} {
		t.Run(kind, func(t *testing.T) {
			a := app.New(app.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), app.WithPublicTrustedProxies("none"), app.WithPublicRoute(webhooks.Pattern, f.m, app.PublicRateLimit("webhook")))
			for i := range 21 {
				path := "https://app.example.com/api/webhooks/" + testSource
				var reader io.Reader = bytes.NewReader(bytes.Repeat([]byte("x"), 1025))
				want := 413
				switch kind {
				case "unknown":
					path = "https://app.example.com/api/webhooks/unknown"
					want = 404
				case "read":
					reader = failedBody{}
					want = 400
				}
				if i == 20 {
					want = 429
				}
				r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, reader)
				r.RemoteAddr = "127.0.0.1:1234"
				w := httptest.NewRecorder()
				a.Handler().ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("request %d: status=%d want=%d", i, w.Code, want)
				}
			}
		})
	}
	if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 0 {
		t.Fatalf("events=%d", n)
	}
}
