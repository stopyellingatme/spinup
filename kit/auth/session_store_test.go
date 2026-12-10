package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

// encodeSession encodes values with the codec of the session manager of f.
func (f *fixture) encodeSession(t *testing.T, expiry time.Time, values map[string]any) []byte {
	t.Helper()
	data, err := f.auth.sessions.Codec.Encode(expiry, values)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A deleted token stays dead: a later commit of the same token makes no row
// that FindCtx returns (ADR 0043 section 4.10).
func TestSessionStoreDeletedTokenStaysDead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	store := sessionStore{a: f.auth}
	ctx := t.Context()
	expiry := time.Now().Add(time.Hour)
	values := map[string]any{sessionUserKey: int64(1), sessionTenantKey: int64(2)}
	commit := func(token string, values map[string]any) {
		t.Helper()
		if err := store.CommitCtx(ctx, token, f.encodeSession(t, expiry, values), expiry); err != nil {
			t.Fatalf("commit %s: %v", token, err)
		}
	}
	found := func(token string) bool {
		t.Helper()
		_, ok, err := store.FindCtx(ctx, token)
		if err != nil {
			t.Fatalf("find %s: %v", token, err)
		}
		return ok
	}

	// A new token inserts, and a commit of a live token updates.
	commit("t1", values)
	if !found("t1") {
		t.Fatal("a new session is not readable")
	}
	commit("t1", map[string]any{sessionUserKey: int64(1), sessionTenantKey: int64(3)})
	if n := queryInt(t, f.pool, `SELECT tenant_id FROM sessions WHERE token = 't1'`); n != 3 {
		t.Fatalf("tenant after the update = %d, want 3", n)
	}

	// After DeleteCtx, a late commit of the same token makes no readable row.
	if err := store.DeleteCtx(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if found("t1") {
		t.Fatal("a deleted session is readable")
	}
	commit("t1", values)
	if found("t1") {
		t.Fatal("a commit after the delete made the session readable again")
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE token = 't1' AND (user_id IS NOT NULL OR tenant_id IS NOT NULL OR octet_length(data) > 0)`); n != 0 {
		t.Fatalf("the deleted token keeps data, a user, or a tenant: %d rows", n)
	}
	// The cleanup removes the dead token after its expiry.
	exec(t, f.pool, `UPDATE sessions SET expiry = now() - interval '1 second' WHERE token = 't1'`)
	if err := f.auth.deleteExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE token = 't1'`); n != 0 {
		t.Fatalf("rows of the dead token after the cleanup = %d, want 0", n)
	}

	// A delete of a token that has no row also blocks a later commit.
	if err := store.DeleteCtx(ctx, "t2"); err != nil {
		t.Fatal(err)
	}
	commit("t2", values)
	if found("t2") {
		t.Fatal("a commit after the delete of an unknown token made a readable session")
	}

	// An expired session is not readable, and a commit does not bring it back.
	commit("t3", values)
	exec(t, f.pool, `UPDATE sessions SET expiry = now() - interval '1 second' WHERE token = 't3'`)
	if found("t3") {
		t.Fatal("an expired session is readable")
	}
	commit("t3", values)
	if found("t3") {
		t.Fatal("a commit made an expired session readable again")
	}
}

// A request that loaded a session before the token renewal of another request
// cannot bring the old token back when it commits (ADR 0043 section 4.10). With
// an idle timeout, each request commits its session.
func TestSessionRenewDuringRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		renew func(t *testing.T, f *fixture, cookie string, team int64) string // returns the new cookie, or ""
	}{
		{"tenant switch", func(t *testing.T, f *fixture, cookie string, team int64) string {
			res := f.switchTenant(t, cookie, map[string]any{"tenant_id": team})
			if res.Code != http.StatusOK || sessionCookie(res) == nil {
				t.Fatalf("switch: %d %s", res.Code, res.Body)
			}
			return sessionCookie(res).Value
		}},
		{"sign-out", func(t *testing.T, f *fixture, cookie string, _ int64) string {
			res := f.do(t, request{method: http.MethodPost, path: "/api/auth/logout", cookie: cookie})
			if res.Code != http.StatusNoContent {
				t.Fatalf("logout: %d %s", res.Code, res.Body)
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, WithIdleTimeout(time.Hour), WithLifetime(24*time.Hour))
			cookie := f.register(t, "ana@example.com")
			ana := f.userID(t, "ana@example.com")
			team := f.newTeam(t, "team")
			exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, team, ana, f.auth.roles.Default)

			// Request A loads the session and waits in its handler.
			started, release := make(chan struct{}), make(chan struct{})
			slow := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(started)
				<-release
				w.WriteHeader(http.StatusNoContent)
			}), httpx.RequestID(), f.auth.Middleware())
			done := make(chan *httptest.ResponseRecorder)
			go func() {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://api.test/api/slow", nil)
				r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
				rec := httptest.NewRecorder()
				slow.ServeHTTP(rec, r)
				done <- rec
			}()
			<-started

			next := tc.renew(t, f, cookie, team)
			close(release)
			if rec := <-done; rec.Code != http.StatusNoContent {
				t.Fatalf("request A: %d %s", rec.Code, rec.Body)
			}

			if user, ok := f.sessionUser(t, cookie); ok {
				t.Fatalf("the old token works after request A: %+v", user)
			}
			if next != "" {
				if user, ok := f.sessionUser(t, next); !ok || user.TenantID != team {
					t.Fatalf("session of the new token = %+v, %v, want tenant %d", user, ok, team)
				}
			}
		})
	}
}
