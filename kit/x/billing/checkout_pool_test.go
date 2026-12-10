package billing

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

// TestCheckoutOneConnection checks that the Checkout route uses only the
// connection that holds the advisory lock of the tenant (ADR 0052 section 8.7,
// finding 1 of REV-M6c3). A service on a pool of one connection must serve it.
func TestCheckoutOneConnection(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx

	cfg, err := pgxpool.ParseConfig(testkit.URL(t, tf.pool))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns, cfg.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	svc, err := New(one, *setupConfig(), tf.client, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), WithClock(tf.clock.Now), WithPublicOrigin(testOrigin))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Routes(tf.auth)(mux)
	h := httpx.Chain(mux, tf.auth.Middleware())

	checkout := func(u auth.User) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, "POST", "http://api.test"+SessionPrefix+"/checkout", strings.NewReader(`{"price":"pro_monthly"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		authtest.AsUser(h, u).ServeHTTP(w, r)
		return w
	}

	// One Checkout of tenant A completes within the request time.
	first := sessionOf(t, checkout(fx.AdminA))

	// Two Checkouts of tenants A and B at one time both complete.
	answers := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	wg.Go(func() { answers[0] = checkout(fx.AdminA) })
	wg.Go(func() { answers[1] = checkout(fx.AdminB) })
	wg.Wait()
	if got := sessionOf(t, answers[0]); got != first {
		t.Fatalf("tenant A got session %s, want %s", got, first)
	}
	if got := sessionOf(t, answers[1]); got == first {
		t.Fatalf("tenant B got the session of tenant A: %s", got)
	}
	if n := len(tf.sessionRequests()); n != 2 {
		t.Fatalf("the fake got %d session requests, want 2", n)
	}
	if s := one.Stat(); s.AcquiredConns() != 0 {
		t.Fatalf("%d connections stay acquired after the requests", s.AcquiredConns())
	}
}
