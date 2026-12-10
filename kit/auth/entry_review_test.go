package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/mail"
)

func TestEntryRefusesOIDCRoutes(t *testing.T) {
	p := newOIDCTestProvider(t)
	server := httptest.NewServer(p.server.handler)
	t.Cleanup(server.Close)
	p.server.URL = server.URL
	t.Setenv("AUTH_OIDC_PROVIDERS", "test")
	t.Setenv("AUTH_OIDC_TEST_ISSUER", server.URL)
	t.Setenv("AUTH_OIDC_TEST_CLIENT_ID", "client")
	t.Setenv("AUTH_OIDC_TEST_CLIENT_SECRET", "secret")
	t.Setenv("AUTH_OIDC_COOKIE_KEY", strings.Repeat("A", 43))
	t.Setenv("PUBLIC_ORIGIN", "http://app.example.com")
	f, home, target := entryFixture(t, nil)
	sql, err := os.ReadFile("../../internal/templates/packs/auth/files/api/db/kit/00004_oidc_identities.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(sql), "-- +goose Down")
	exec(t, f.pool, up)
	start := f.do(t, request{method: "GET", path: "/api/auth/oidc/test/start"})
	if start.Code != http.StatusSeeOther {
		t.Fatalf("prepare flow = %d %s", start.Code, start.Body)
	}
	grant := httptest.NewRecorder()
	p.server.handler.ServeHTTP(grant, httptest.NewRequestWithContext(t.Context(), "GET", start.Header().Get("Location"), nil))
	callback, err := url.Parse(grant.Header().Get("Location"))
	if err != nil || callback.RawQuery == "" {
		t.Fatalf("prepare callback = %v, %v", callback, err)
	}
	cookie, _ := enterTenant(t, f, home, target)
	f.auth.sessions.IdleTimeout = time.Hour
	for _, mode := range []string{"read", "write"} {
		if mode == "write" {
			startEntryWrite(t, f, cookie)
		}
		for _, path := range []string{"/api/auth/oidc/test/start", callback.RequestURI()} {
			t.Run(mode+path, func(t *testing.T) {
				before := authRows(t, f)
				req := httptest.NewRequestWithContext(t.Context(), "GET", "http://app.example.com"+path, nil)
				req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
				req.AddCookie(start.Result().Cookies()[0])
				res := httptest.NewRecorder()
				f.handler.ServeHTTP(res, req)
				assertEntryRefused(t, res)
				for _, got := range res.Result().Cookies() {
					if got.Name != CookieName || got.Value != cookie {
						t.Fatalf("OIDC refusal changed a cookie: %+v", got)
					}
				}
				if after := authRows(t, f); after != before {
					t.Fatal("OIDC refusal changed a user, identity, or session")
				}
			})
		}
	}
	if got := p.tokens.Load(); got != 0 {
		t.Fatalf("refused callbacks exchanged %d tokens", got)
	}
}

func authRows(t *testing.T, f *fixture) string {
	t.Helper()
	var result string
	err := f.pool.QueryRow(t.Context(), `SELECT jsonb_build_array(
	 (SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM users u),
	 (SELECT jsonb_agg(to_jsonb(i) ORDER BY provider, subject) FROM user_identities i),
	 (SELECT jsonb_agg(to_jsonb(s) ORDER BY token) FROM sessions s))::text`).Scan(&result)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertEntryRefused(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	want := "An operator in a tenant cannot do this. Try: exit the tenant, and ask an admin of the tenant to do it."
	if res.Code != http.StatusForbidden || problemOf(t, res).Detail != want || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("entry refusal = %d %s", res.Code, res.Body)
	}
}

func startEntryWrite(t *testing.T, f *fixture, cookie string) {
	t.Helper()
	res := f.do(t, request{method: "POST", path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}})
	if res.Code != http.StatusOK {
		t.Fatalf("write start = %d %s", res.Code, res.Body)
	}
}

func TestEntryRefusesPasswordReset(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	entryMux(t, f, func(mux *http.ServeMux) {
		if err := f.auth.ResetRoutes(mux, WithMailer(&mail.Capture{}), WithResetFrom("app@example.com"), WithResetURL("https://app.example.com/reset")); err != nil {
			t.Fatal(err)
		}
	})
	cookie, _ := enterTenant(t, f, home, target)
	for _, mode := range []string{"read", "write"} {
		if mode == "write" {
			startEntryWrite(t, f, cookie)
		}
		for _, path := range []string{pathResetRequest, pathResetConfirm} {
			t.Run(mode+path, func(t *testing.T) {
				res := f.do(t, request{method: "POST", path: path, cookie: cookie})
				if mode == "read" {
					if res.Code != http.StatusForbidden {
						t.Fatalf("read refusal = %d %s", res.Code, res.Body)
					}
					return
				}
				assertEntryRefused(t, res)
			})
		}
	}
}

func TestEntryRefusesCredentialsUntilExit(t *testing.T) {
	for _, path := range []string{pathLogin, pathRegister} {
		t.Run(path, func(t *testing.T) {
			var exits []Event
			f, home, target := entryFixture(t, func(ctx context.Context, q Execer, e Event) error {
				if e.Name == "admin.tenant.exited" {
					exits = append(exits, e)
				}
				return nil
			})
			cookie, e := enterTenant(t, f, home, target)
			startEntryWrite(t, f, cookie)
			email := "operator@example.com"
			if path == pathRegister {
				email = "registration@example.com"
			}
			res := f.do(t, request{method: "POST", path: path, cookie: cookie, body: creds(email, goodPassword)})
			assertEntryRefused(t, res)
			if len(exits) != 0 || queryInt(t, f.pool, `SELECT count(*) FROM operator_entries WHERE id=$1 AND ended_at IS NULL`, e.ID) != 1 {
				t.Fatal("credential request ended the entry")
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM users`); n != 1 {
				t.Fatalf("credential refusal left %d users", n)
			}
			res = f.do(t, request{method: "POST", path: "/api/admin/entry/exit", cookie: cookie})
			if res.Code != http.StatusOK || len(exits) != 1 || exits[0].EntryID != e.ID || exits[0].Cause != "exit" {
				t.Fatalf("exit = %d, events = %+v", res.Code, exits)
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries WHERE id=$1 AND ended_at IS NOT NULL AND end_cause='exit'`, e.ID); n != 1 {
				t.Fatal("exit did not end the entry row")
			}
		})
	}
}

func TestEntryRejectsChangedSourceSession(t *testing.T) {
	for _, change := range []string{"logout", "expired", "replaced"} {
		t.Run(change, func(t *testing.T) {
			f, home, target := entryFixture(t, nil)
			base := f.handler
			mux := http.NewServeMux()
			f.auth.Routes(mux)
			f.handler = f.auth.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The source has loaded. Change it through another request before enter runs.
				f.handler = base
				switch change {
				case "logout":
					res := f.do(t, request{method: "POST", path: "/api/auth/logout", cookie: home})
					if res.Code != http.StatusNoContent {
						t.Fatalf("logout = %d %s", res.Code, res.Body)
					}
				case "expired":
					exec(t, f.pool, `UPDATE sessions SET expiry=$1 WHERE user_id IS NOT NULL`, time.Now().Add(-time.Minute))
				case "replaced":
					res := f.do(t, request{method: "POST", path: pathLogin, cookie: home, body: creds("operator@example.com", goodPassword)})
					if res.Code != http.StatusOK {
						t.Fatalf("replacement = %d %s", res.Code, res.Body)
					}
				}
				mux.ServeHTTP(w, r)
			}))
			res := f.do(t, request{method: "POST", path: fmt.Sprintf("/api/admin/tenants/%d/enter", target), cookie: home, body: map[string]any{"reason": "Inspect a test record"}})
			if res.Code != http.StatusUnauthorized && res.Code != http.StatusConflict {
				t.Errorf("changed source entry = %d %s", res.Code, res.Body)
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries`); n != 0 {
				t.Errorf("changed source created %d entry rows", n)
			}
			want := int64(0)
			if change == "replaced" {
				want = 1
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE user_id IS NOT NULL AND expiry>now() AND octet_length(data)>0`); n != want {
				t.Errorf("changed source left %d live sessions, want %d", n, want)
			}
		})
	}
}

func TestEntrySessionFailureRollsBack(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	exec(t, f.pool, `CREATE FUNCTION refuse_entry_session() RETURNS trigger LANGUAGE plpgsql AS $$
	 BEGIN
	 IF NEW.entry_id IS NOT NULL THEN RAISE EXCEPTION 'synthetic session failure'; END IF;
	 RETURN NEW;
	 END $$;
	 CREATE CONSTRAINT TRIGGER refuse_entry_session AFTER INSERT OR UPDATE ON sessions
	 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_entry_session()`)
	res := f.do(t, request{method: "POST", path: fmt.Sprintf("/api/admin/tenants/%d/enter", target), cookie: home, body: map[string]any{"reason": "Inspect a test record"}})
	if res.Code < 500 {
		t.Fatalf("failed session commit = %d %s", res.Code, res.Body)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries`); n != 0 {
		t.Errorf("failed session commit left %d entry rows", n)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("failed session commit left %d session rows, want 1", n)
	}
	res = f.do(t, request{method: "GET", path: "/api/session", cookie: home})
	if res.Code != http.StatusOK {
		t.Fatalf("source session did not roll back = %d %s", res.Code, res.Body)
	}
}
