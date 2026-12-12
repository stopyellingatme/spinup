package webhooks_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// TestFullChain proves why the public route exists (ADR 0044 sections 2.5 and 14.3).
func TestFullChain(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t, "apikeys")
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
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)})
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := body("item_created", "evt_1")
	send := func(h http.Handler) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/webhooks/"+testSource, bytes.NewReader(b))
		r.Header.Set("X-Test-Signature", webhookstest.Sign(testSecret, b))
		r.Header.Set("Authorization", "Bearer not-a-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	public := app.New(app.WithLogger(quiet), app.WithMiddleware(a.Middleware(), keys.Middleware()),
		app.WithPublicRoute(webhooks.Pattern, f.m, app.PublicMaxBody(f.m.MaxBody())))
	if w := send(public.Handler()); w.Code != http.StatusNoContent {
		t.Fatalf("public route: %d %s, want 204", w.Code, w.Body)
	}
	if e := onlyEvent(t, pool); e.Status != "pending" {
		t.Fatalf("event = %+v", e)
	}

	inside := app.New(app.WithLogger(quiet), app.WithMiddleware(a.Middleware(), keys.Middleware()),
		app.WithRoutes(func(mux *http.ServeMux) { mux.Handle(webhooks.Pattern, f.m) }))
	if w := send(inside.Handler()); w.Code != http.StatusUnauthorized {
		t.Fatalf("route inside the middleware: %d %s, want 401", w.Code, w.Body)
	}
	if f.run() != 1 || c.count() != 1 {
		t.Errorf("handler calls = %d, want 1", c.count())
	}
}
