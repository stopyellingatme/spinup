package live_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/live"
	"github.com/stopyellingatme/spinup/kit/x/live/livetest"
)

const sessionCheckEvery = 100 * time.Millisecond

func streamAuth(t *testing.T, pool *pgxpool.Pool) *auth.Auth {
	t.Helper()
	a, err := auth.New(pool, auth.WithSecureCookie(false), auth.WithEntry(), auth.WithEvents(func(context.Context, auth.Execer, auth.Event) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func entryStreamDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	return testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "live")))
}

func streamRequest(t *testing.T, h http.Handler, method, path string, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "http://example.com"+path, strings.NewReader(body))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func memberCookie(t *testing.T, a *auth.Auth) *http.Cookie {
	t.Helper()
	mux := http.NewServeMux()
	a.Routes(mux)
	rec := streamRequest(t, a.Middleware()(mux), "POST", "/api/auth/register", nil, `{"email":"member@example.com","password":"synthetic test password"}`)
	if rec.Code != 201 {
		t.Fatalf("register = %d %s", rec.Code, rec.Body)
	}
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == auth.CookieName {
			return cookie
		}
	}
	t.Fatal("the registration returned no session cookie")
	return nil
}

func TestStreamCheckSeesChangesFromAnotherAuth(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	cases := []struct {
		cause string
		write bool
	}{
		{"exit", false}, {"exit", true}, {"sign_out", false}, {"sign_out", true},
		{"operator_cleared", false}, {"operator_cleared", true},
		{"entry_expired", false}, {"session_expired", false}, {"membership_removed", false},
	}
	for _, tc := range cases {
		name := tc.cause
		if tc.write {
			name += "/write"
		}
		t.Run(name, func(t *testing.T) {
			pool := entryStreamDB(t)
			first, second := streamAuth(t, pool), streamAuth(t, pool)
			fx := authtest.TwoTenants(t, pool, auth.DefaultRoles())
			if _, err := pool.Exec(t.Context(), `UPDATE users SET email=id::text||'@example.com'`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `UPDATE users SET operator=true,email='operator@example.com' WHERE id=$1`, fx.AdminB.ID); err != nil {
				t.Fatal(err)
			}
			cookie := authtest.AsEntry(t, &fx, fx.AdminB, fx.TenantA, tc.write)
			if tc.cause == "membership_removed" {
				cookie = memberCookie(t, second)
			}
			checks := make(chan error, 8)
			check := func(ctx context.Context, r *http.Request) error {
				err := first.Recheck(ctx, r)
				checks <- err
				return err
			}
			hub := livetest.Hub(t, pool, live.WithHeartbeat(time.Hour), live.WithStreamCheck(check, sessionCheckEvery))
			stream := livetest.Open(t, first.Middleware()(hub.Stream(shared("notes"))), "http://example.com/api/live/notes/live", func(r *http.Request) { r.AddCookie(cookie) })
			if stream.Status() != 200 {
				t.Fatalf("stream status = %d", stream.Status())
			}
			next(t, stream, "ready")
			select {
			case err := <-checks:
				if err != nil {
					t.Fatalf("unchanged check = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("the session check did not run")
			}
			mux := http.NewServeMux()
			second.Routes(mux)
			switch tc.cause {
			case "exit", "sign_out":
				path, want := "/api/admin/entry/exit", 200
				if tc.cause == "sign_out" {
					path, want = "/api/auth/logout", 204
				}
				rec := streamRequest(t, second.Middleware()(mux), "POST", path, cookie, "")
				if rec.Code != want {
					t.Fatalf("%s = %d %s", tc.cause, rec.Code, rec.Body)
				}
			case "operator_cleared":
				if err := second.SetOperator(t.Context(), "operator@example.com", false); err != nil {
					t.Fatal(err)
				}
			case "entry_expired":
				if _, err := pool.Exec(t.Context(), `UPDATE operator_entries SET started_at=started_at-interval '2 hours',expires_at=expires_at-interval '2 hours',write_until=write_until-interval '2 hours'`); err != nil {
					t.Fatal(err)
				}
			case "session_expired":
				if _, err := pool.Exec(t.Context(), `UPDATE sessions SET expiry=current_timestamp-interval '1 second'`); err != nil {
					t.Fatal(err)
				}
			case "membership_removed":
				if _, err := pool.Exec(t.Context(), `DELETE FROM memberships WHERE user_id=(SELECT id FROM users WHERE email='member@example.com')`); err != nil {
					t.Fatal(err)
				}
			}
			// Allow time for the query and the scheduler after the next interval.
			event, err := stream.Next(sessionCheckEvery + 50*time.Millisecond)
			if err != nil || event.Name != "bye" || event.Data != `{"reason":"session"}` {
				t.Fatalf("session end = %+v, %v", event, err)
			}
			if _, err := stream.Next(time.Second); !errors.Is(err, io.EOF) {
				t.Fatalf("after bye = %v", err)
			}
		})
	}
}

func TestStreamCheckReadError(t *testing.T) {
	pool := streamDB(t)
	readErr := errors.New("synthetic read failure")
	check := func(context.Context, *http.Request) error { return readErr }
	hub := livetest.Hub(t, pool, live.WithStreamCheck(check, sessionCheckEvery), live.WithHeartbeat(time.Hour))
	stream := livetest.Open(t, hub.Stream(shared("notes")), "http://example.com/api/live/notes/live")
	next(t, stream, "ready")
	event, err := stream.Next(sessionCheckEvery + 50*time.Millisecond)
	if err != nil || event.Name != "bye" || event.Data != `{"reason":"session"}` {
		t.Fatalf("read failure = %+v, %v", event, err)
	}
	end(t, stream)
}

func TestStreamCheckTimerSurvivesPatchesAndPings(t *testing.T) {
	pool := streamDB(t)
	calls := 0
	check := func(context.Context, *http.Request) error {
		calls++
		if calls == 3 {
			return errors.New("synthetic read failure")
		}
		return nil
	}
	hub := livetest.Hub(t, pool, live.WithStreamCheck(check, sessionCheckEvery), live.WithHeartbeat(10*time.Millisecond), live.WithPollInterval(5*time.Millisecond))
	stream := livetest.Open(t, hub.Stream(shared("notes")), "http://example.com/api/live/notes/live")
	next(t, stream, "ready")
	deadline := time.Now().Add(3*sessionCheckEvery + 75*time.Millisecond)
	pings, patches := 0, 0
	for {
		event, err := stream.Next(time.Until(deadline))
		if err != nil {
			t.Fatalf("the check timer moved: %v", err)
		}
		switch event.Name {
		case "":
			pings++
			publishTx(t, pool, live.SharedKey("notes"), live.Touch("sample"))
		case "patch":
			patches++
		case "bye":
			if event.Data != `{"reason":"session"}` || pings == 0 || patches == 0 {
				t.Fatalf("bye = %+v, pings = %d, patches = %d", event, pings, patches)
			}
			end(t, stream)
			return
		default:
			t.Fatalf("unexpected event = %+v", event)
		}
	}
}

func TestStreamWithoutCheckKeepsSessionAtConnect(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	pool := entryStreamDB(t)
	first, second := streamAuth(t, pool), streamAuth(t, pool)
	fx := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	if _, err := pool.Exec(t.Context(), `UPDATE users SET email=id::text||'@example.com'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET operator=true,email='operator@example.com' WHERE id=$1`, fx.AdminB.ID); err != nil {
		t.Fatal(err)
	}
	cookie := authtest.AsEntry(t, &fx, fx.AdminB, fx.TenantA, false)
	hub := livetest.Hub(t, pool, live.WithHeartbeat(20*time.Millisecond))
	stream := livetest.Open(t, first.Middleware()(hub.Stream(shared("notes"))), "http://example.com/api/live/notes/live", func(r *http.Request) { r.AddCookie(cookie) })
	next(t, stream, "ready")
	if err := second.SetOperator(t.Context(), "operator@example.com", false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * sessionCheckEvery)
	for time.Now().Before(deadline) {
		event, err := stream.Next(time.Second)
		if err != nil || event.Name != "" || event.Data != "ping" {
			t.Fatalf("stream without a check = %+v, %v", event, err)
		}
	}
}

type streamBearer struct{}

func (streamBearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, auth.User{ID: 42, TenantID: 7}, nil
}

func TestBearerStreamSurvivesChecks(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	pool := entryStreamDB(t)
	a, err := auth.New(pool, auth.WithBearer(streamBearer{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	checks := make(chan error, 4)
	check := func(ctx context.Context, r *http.Request) error {
		err := a.Recheck(ctx, r)
		checks <- err
		return err
	}
	hub := livetest.Hub(t, pool, live.WithHeartbeat(time.Hour), live.WithPollInterval(5*time.Millisecond), live.WithStreamCheck(check, 30*time.Millisecond))
	stream := livetest.Open(t, a.Middleware()(hub.Stream(shared("notes"))), "http://example.com/api/live/notes/live", func(r *http.Request) { r.Header.Set("Authorization", "Bearer synthetic") })
	next(t, stream, "ready")
	for range 2 {
		select {
		case err := <-checks:
			if err != nil {
				t.Fatalf("bearer check = %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("check did not run")
		}
	}
	publishTx(t, pool, live.SharedKey("notes"), live.Touch("sample"))
	next(t, stream, "patch")
}

func TestEntryStreamEndsAtExpiry(t *testing.T) {
	pool := streamDB(t)
	expiry := time.Now().Add(200 * time.Millisecond)
	hub := livetest.Hub(t, pool, live.WithHeartbeat(time.Hour), live.WithPollInterval(5*time.Millisecond), live.WithStreamCheck(func(context.Context, *http.Request) error { return nil }, 5*time.Second))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.ContextWithEntry(r.Context(), auth.Entry{ID: 1, ExpiresAt: expiry})
		hub.Stream(shared("notes")).ServeHTTP(w, r.WithContext(ctx))
	})
	stream := livetest.Open(t, handler, "http://example.com/api/live/notes/live")
	next(t, stream, "ready")
	event, err := stream.Next(time.Until(expiry) + 500*time.Millisecond)
	if err != nil || event.Name != "bye" || event.Data != `{"reason":"session"}` {
		t.Fatalf("entry end = %+v, %v", event, err)
	}
	publishTx(t, pool, live.SharedKey("notes"), live.Touch("sample"))
	if _, err := stream.Next(time.Second); !errors.Is(err, io.EOF) {
		t.Fatalf("after expiry = %v, want EOF", err)
	}
}
