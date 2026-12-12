package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestEntryContext(t *testing.T) {
	e := Entry{ID: 4, TenantID: 8, OperatorID: 3, ExpiresAt: time.Now().Add(time.Hour)}
	ctx := ContextWithEntry(context.Background(), e)
	if got, ok := EntryFrom(ctx); !ok || got != e {
		t.Fatalf("entry = %+v, %v", got, ok)
	}
	if _, ok := EntryFrom(context.WithValue(ctx, bearerContextKey, true)); ok {
		t.Fatal("a bearer request has an entry")
	}
	now := time.Now()
	for _, tc := range []struct {
		until, expiry time.Time
		want          bool
	}{
		{time.Time{}, now.Add(time.Hour), false}, {now, now.Add(time.Hour), false},
		{now.Add(time.Minute), now.Add(time.Hour), true}, {now.Add(time.Hour), now, false},
	} {
		if got := (Entry{WriteUntil: tc.until, ExpiresAt: tc.expiry}).Write(now); got != tc.want {
			t.Errorf("Write = %v", got)
		}
	}
}

func TestEntryOption(t *testing.T) {
	f := newFixture(t)
	_, err := New(f.pool, WithEntry())
	want := "auth: cannot turn on the operator entry: no event sink is set\nTry: add the audit module (spinup module add audit), or remove auth.WithEntry"
	if err == nil || err.Error() != want {
		t.Fatalf("New = %v", err)
	}
	res := f.do(t, request{method: "POST", path: "/api/admin/tenants/1/enter"})
	if res.Code != 404 {
		t.Fatalf("disabled route = %d", res.Code)
	}
}

func entryFixture(t *testing.T, sink EventSink) (*fixture, string, int64) {
	t.Helper()
	if sink == nil {
		sink = func(context.Context, Execer, Event) error { return nil }
	}
	f := newFixture(t, WithEntry(), WithEvents(sink), func(o *options) { o.now = time.Now })
	cookie := f.register(t, "operator@example.com")
	if err := f.auth.SetOperator(t.Context(), "operator@example.com", true); err != nil {
		t.Fatal(err)
	}
	var target int64
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO tenants(name) VALUES ('Example tenant') RETURNING id`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	return f, cookie, target
}

func enterTenant(t *testing.T, f *fixture, cookie string, target int64) (string, Entry) {
	t.Helper()
	res := f.do(t, request{method: "POST", path: fmt.Sprintf("/api/admin/tenants/%d/enter", target), cookie: cookie, body: map[string]any{"reason": "Inspect a test record", "minutes": 30}})
	if res.Code != 200 {
		t.Fatalf("enter = %d %s", res.Code, res.Body)
	}
	body := testkit.DecodeJSON[sessionResponse](t, res)
	if body.User.Operator || body.User.TenantID != target || body.User.Role != f.auth.roles.Admin || body.Entry == nil || body.Tenant == nil || body.Entry.TenantName != "Example tenant" {
		t.Fatalf("entry response = %+v", body)
	}
	return sessionCookie(res).Value, Entry{ID: body.Entry.ID, TenantID: target, OperatorID: body.User.ID, ExpiresAt: body.Entry.ExpiresAt}
}

func entryMux(t *testing.T, f *fixture, extra func(*http.ServeMux)) {
	t.Helper()
	mux := http.NewServeMux()
	f.auth.Routes(mux)
	if err := f.auth.TeamRoutes(mux); err != nil {
		t.Fatal(err)
	}
	mux.Handle("/api/test", f.auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	mux.Handle("GET /api/admin/test", f.auth.RequireOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	mux.Handle("POST /api/shared", f.auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := UserFrom(r.Context())
		if !u.Operator {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	if extra != nil {
		extra(mux)
	}
	f.handler = f.auth.Middleware()(mux)
}

func TestEntryReadOnlyAndWrite(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	entryMux(t, f, nil)
	cookie, e := enterTenant(t, f, home, target)
	if res := f.do(t, request{method: "GET", path: "/api/session", cookie: home}); res.Code != 401 {
		t.Fatal("old token still works")
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		res := f.do(t, request{method: method, path: "/api/test", cookie: cookie})
		if res.Code != 403 || !strings.HasSuffix(problemOf(t, res).Type, "entry_read_only") || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d %s", method, res.Code, res.Body)
		}
	}
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		if res := f.do(t, request{method: method, path: "/api/test", cookie: cookie}); res.Code != 204 {
			t.Fatalf("%s = %d", method, res.Code)
		}
	}
	for _, mode := range []bool{false, true} {
		if mode {
			res := f.do(t, request{method: "POST", path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}})
			if res.Code != 200 {
				t.Fatalf("write start = %d %s", res.Code, res.Body)
			}
			if res := f.do(t, request{method: "PATCH", path: "/api/test", cookie: cookie}); res.Code != 204 {
				t.Fatalf("write = %d", res.Code)
			}
		}
		if res := f.do(t, request{method: "GET", path: "/api/admin/test", cookie: cookie}); res.Code != 403 {
			t.Fatalf("operator guard = %d", res.Code)
		}
		if res := f.do(t, request{method: "POST", path: "/api/shared", cookie: cookie}); res.Code != 403 {
			t.Fatalf("shared write = %d", res.Code)
		}
		body := testkit.DecodeJSON[sessionResponse](t, f.do(t, request{method: "GET", path: "/api/session", cookie: cookie}))
		if body.User.Operator || body.Entry == nil {
			t.Fatalf("session = %+v", body)
		}
		for _, route := range []struct{ method, path string }{
			{"POST", "/api/auth/invitations/accept"}, {"POST", "/api/tenant/invitations"}, {"DELETE", "/api/tenant/invitations/1"},
			{"PUT", "/api/tenant/members/1"}, {"DELETE", "/api/tenant/members/1"}, {"PUT", "/api/tenant"},
		} {
			if res := f.do(t, request{method: route.method, path: route.path, cookie: cookie}); res.Code != 403 {
				t.Fatalf("never %s %s = %d", route.method, route.path, res.Code)
			}
		}
	}
	exec(t, f.pool, `UPDATE operator_entries SET write_until = now() - interval '1 second' WHERE id=$1`, e.ID)
	if res := f.do(t, request{method: "PATCH", path: "/api/test", cookie: cookie}); res.Code != 403 {
		t.Fatalf("expired write = %d", res.Code)
	}
	res := f.do(t, request{method: "DELETE", path: "/api/admin/entry/write", cookie: cookie})
	if res.Code != 200 || testkit.DecodeJSON[sessionResponse](t, res).Entry.WriteUntil != nil {
		t.Fatalf("stop write = %d %s", res.Code, res.Body)
	}
}

func TestEntryEndAndRecheck(t *testing.T) {
	for _, cause := range []string{"exit", "sign_out", "operator_cleared", "direct", "expired", "clock", "tenant_removed", "membership_removed", "unchanged"} {
		t.Run(cause, func(t *testing.T) {
			f, home, target := entryFixture(t, nil)
			a2, err := New(f.pool, WithEntry(), WithEvents(f.auth.events), WithSecureCookie(false), withEnv(map[string]string{"AUTH_RATE_LIMIT": "off"}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a2.Close(context.Background()) })
			mux2 := http.NewServeMux()
			a2.Routes(mux2)
			second := a2.Middleware()(mux2)
			cookie, e := enterTenant(t, f, home, target)
			if cause == "membership_removed" {
				cookie = f.register(t, "member@example.com")
			}
			var held *http.Request
			entryMux(t, f, func(m *http.ServeMux) {
				m.HandleFunc("GET /api/hold", func(w http.ResponseWriter, r *http.Request) { held = r; w.WriteHeader(http.StatusNoContent) })
			})
			f.do(t, request{method: "GET", path: "/api/hold", cookie: cookie})
			if err := f.auth.Recheck(t.Context(), held); err != nil {
				t.Fatalf("unchanged = %v", err)
			}
			var replacement string
			switch cause {
			case "exit", "sign_out":
				path := "/api/admin/entry/exit"
				if cause == "sign_out" {
					path = "/api/auth/logout"
				}
				req := httptest.NewRequestWithContext(t.Context(), "POST", "http://example.com"+path, nil)
				req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
				res := httptest.NewRecorder()
				second.ServeHTTP(res, req)
				if cause == "exit" {
					if res.Code != 200 {
						t.Fatalf("exit = %d %s", res.Code, res.Body)
					}
					replacement = sessionCookie(res).Value
				}
				if cause == "sign_out" && res.Code != 204 {
					t.Fatalf("logout = %d %s", res.Code, res.Body)
				}
				var got string
				if err := f.pool.QueryRow(t.Context(), `SELECT end_cause FROM operator_entries WHERE id=$1`, e.ID).Scan(&got); err != nil || got != cause {
					t.Fatalf("cause = %s, %v", got, err)
				}
			case "operator_cleared":
				if err := a2.SetOperator(t.Context(), "operator@example.com", false); err != nil {
					t.Fatal(err)
				}
				var got string
				if err := f.pool.QueryRow(t.Context(), `SELECT end_cause FROM operator_entries WHERE id=$1`, e.ID).Scan(&got); err != nil || got != cause {
					t.Fatalf("cause = %s, %v", got, err)
				}
			case "direct":
				exec(t, f.pool, `UPDATE users SET operator=false WHERE id=$1`, e.OperatorID)
			case "expired":
				exec(t, f.pool, `UPDATE operator_entries SET started_at=started_at-interval '2 hours',expires_at=expires_at-interval '2 hours',write_until=write_until-interval '2 hours' WHERE id=$1`, e.ID)
			case "clock":
				f.auth.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			case "tenant_removed":
				exec(t, f.pool, `DELETE FROM tenants WHERE id=$1`, target)
			case "membership_removed":
				u, _ := UserFrom(held.Context())
				exec(t, f.pool, `DELETE FROM memberships WHERE tenant_id=$1 AND user_id=$2`, u.TenantID, u.ID)
			}
			err = f.auth.Recheck(t.Context(), held)
			if cause == "unchanged" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrSessionChanged) {
				t.Fatalf("Recheck = %v", err)
			}
			if res := f.do(t, request{method: "GET", path: "/api/session", cookie: cookie}); res.Code != 401 {
				t.Fatalf("ended session = %d %s", res.Code, res.Body)
			}
			if replacement != "" {
				res := f.do(t, request{method: "GET", path: "/api/session", cookie: replacement})
				body := testkit.DecodeJSON[sessionResponse](t, res)
				if body.Entry != nil || !body.User.Operator || body.User.TenantID == target {
					t.Fatalf("exit session = %+v", body)
				}
			}
		})
	}
}

func TestEntryEventsFailClosed(t *testing.T) {
	var events []Event
	fail := ""
	sink := func(ctx context.Context, q Execer, e Event) error {
		if e.Name == fail {
			return errors.New("synthetic sink failure")
		}
		events = append(events, e)
		return nil
	}
	f, home, target := entryFixture(t, sink)
	calls := 0
	entryMux(t, f, func(mux *http.ServeMux) {
		mux.HandleFunc("/api/counted", func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusNoContent)
		})
	})
	cookie, e := enterTenant(t, f, home, target)
	fail = "admin.tenant.viewed"
	res := f.do(t, request{method: "GET", path: "/api/counted?secret=synthetic", cookie: cookie})
	if res.Code != 503 {
		t.Fatalf("failed view = %d %s", res.Code, res.Body)
	}
	if calls != 0 {
		t.Fatalf("handler calls after failed view = %d, want 0", calls)
	}
	fail = ""
	f.do(t, request{method: "GET", path: "/api/counted?secret=synthetic", cookie: cookie})
	f.do(t, request{method: "GET", path: "/api/session", cookie: cookie})
	f.do(t, request{method: "POST", path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}})
	if calls != 1 {
		t.Fatalf("handler calls after successful view = %d, want 1", calls)
	}
	calls = 0
	fail = "admin.tenant.write"
	if res := f.do(t, request{method: "PATCH", path: "/api/counted", cookie: cookie}); res.Code != 503 {
		t.Fatalf("failed write = %d", res.Code)
	}
	if calls != 0 {
		t.Fatalf("handler calls after failed write = %d, want 0", calls)
	}
	fail = ""
	f.do(t, request{method: "PATCH", path: "/api/counted?secret=synthetic", cookie: cookie})
	if calls != 1 {
		t.Fatalf("handler calls after successful write = %d, want 1", calls)
	}
	f.do(t, request{method: "POST", path: "/api/admin/entry/exit", cookie: cookie})
	var got []string
	for _, ev := range events {
		if strings.HasPrefix(ev.Name, "admin.") {
			got = append(got, ev.Name)
			if ev.EntryID != e.ID || ev.TenantID != target {
				t.Errorf("event = %+v", ev)
			}
			if strings.Contains(ev.Path, "?") {
				t.Error("query in event")
			}
		}
	}
	want := "admin.tenant.entered,admin.tenant.viewed,admin.tenant.write_started,admin.tenant.write,admin.tenant.exited"
	if strings.Join(got, ",") != want {
		t.Fatalf("events = %v", got)
	}
}

func TestEntryMigration(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cookie := f.register(t, "migration@example.com")
	_ = cookie
	var user, tenant int64
	if err := f.pool.QueryRow(ctx, `SELECT user_id,tenant_id FROM memberships LIMIT 1`).Scan(&user, &tenant); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO operator_entries(tenant_id,operator_id,reason,expires_at) VALUES ($1,$2,'Inspect a test record',now()+interval '30 minutes') RETURNING id`
	var id int64
	if err := f.pool.QueryRow(ctx, insert, tenant, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, set := range []string{"reason='short'", "end_cause='other'", "expires_at=started_at+interval '61 minutes'", "write_reason='Change a test record',write_until=expires_at+interval '1 second'", "write_until=expires_at,write_reason=NULL"} {
		if _, err := f.pool.Exec(ctx, `UPDATE operator_entries SET `+set+` WHERE id=$1`, id); pgCode(err) != "23514" {
			t.Errorf("constraint %s = %v", set, err)
		}
	}
	var state string
	if err := f.pool.QueryRow(ctx, `SELECT state FROM tenants WHERE id=$1`, tenant).Scan(&state); err != nil || state != "active" {
		t.Fatalf("state = %s %v", state, err)
	}
	for _, set := range []string{"state='marked'", "state='removing',delete_after=now()", "state='other'"} {
		if _, err := f.pool.Exec(ctx, `UPDATE tenants SET `+set+` WHERE id=$1`, tenant); pgCode(err) != "23514" {
			t.Errorf("tenant check = %v", err)
		}
	}
	exec(t, f.pool, `UPDATE sessions SET entry_id=$1 WHERE user_id=$2`, id, user)
	exec(t, f.pool, `DELETE FROM operator_entries WHERE id=$1`, id)
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE entry_id IS NOT NULL`); n != 0 {
		t.Fatal("entry reference remains")
	}
	if err := f.pool.QueryRow(ctx, insert, tenant, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(t, f.pool, `DELETE FROM tenants WHERE id=$1`, tenant)
	if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries`); n != 0 {
		t.Fatal("entry survives tenant")
	}
	data, err := os.ReadFile("../../internal/templates/packs/auth/files/api/db/kit/00025_operator_entries.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, down, ok := strings.Cut(string(data), "-- +goose Down")
	if !ok {
		t.Fatal("no Down")
	}
	exec(t, f.pool, down)
	var table *string
	if err := f.pool.QueryRow(ctx, `SELECT to_regclass('operator_entries')::text`).Scan(&table); err != nil || table != nil {
		t.Fatalf("Down table = %v %v", table, err)
	}
	var column int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name='sessions' AND column_name='entry_id'`).Scan(&column); err != nil || column != 0 {
		t.Fatalf("Down column = %d %v", column, err)
	}
}

func TestEntryGuardRolesAndBearer(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	for _, role := range f.auth.roles.Names {
		for _, path := range []string{"/api/admin/tenants", "/api/admin/audit", "/api/admin/tenants/1/enter"} {
			ran := false
			h := f.auth.RequireOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true }))
			req := httptest.NewRequestWithContext(t.Context(), "GET", "http://example.com"+path, nil).WithContext(WithUser(t.Context(), User{ID: 1, Role: role}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if ran || rec.Code != 403 {
				t.Fatalf("role %s: %d", role, rec.Code)
			}
		}
	}
	f.auth.bearer = entryBearer{user: User{ID: 1, TenantID: target, Role: f.auth.roles.Admin, Operator: true}}
	cookie, _ := enterTenant(t, f, home, target)
	for _, route := range []struct{ method, path string }{
		{"POST", fmt.Sprintf("/api/admin/tenants/%d/enter", target)},
		{"POST", "/api/admin/entry/write"}, {"DELETE", "/api/admin/entry/write"}, {"POST", "/api/admin/entry/exit"},
	} {
		res := f.do(t, request{method: route.method, path: route.path, cookie: cookie, headers: map[string]string{"Authorization": "Bearer synthetic"}})
		if res.Code != 403 {
			t.Fatalf("bearer %s = %d %s", route.path, res.Code, res.Body)
		}
	}
}

type entryBearer struct{ user User }

func (b entryBearer) AuthenticateBearer(ctx context.Context, token string) (context.Context, User, error) {
	return ctx, b.user, nil
}

func TestEntryValidationAndRollback(t *testing.T) {
	fail := ""
	sink := func(ctx context.Context, q Execer, e Event) error {
		if e.Name == fail {
			return errors.New("synthetic failure")
		}
		return nil
	}
	f, home, target := entryFixture(t, sink)
	path := fmt.Sprintf("/api/admin/tenants/%d/enter", target)
	for _, body := range []any{map[string]any{"reason": "short"}, map[string]any{"reason": strings.Repeat("a", 501)}, map[string]any{"reason": "Inspect a test record", "minutes": 4}, map[string]any{"reason": "Inspect a test record", "minutes": 61}} {
		res := f.do(t, request{method: "POST", path: path, cookie: home, body: body})
		if res.Code != 422 {
			t.Fatalf("validation = %d %s", res.Code, res.Body)
		}
	}
	fail = "admin.tenant.entered"
	res := f.do(t, request{method: "POST", path: path, cookie: home, body: map[string]any{"reason": "Inspect a test record"}})
	if res.Code != 503 || queryInt(t, f.pool, `SELECT count(*) FROM operator_entries`) != 0 {
		t.Fatalf("enter rollback = %d", res.Code)
	}
	fail = ""
	cookie, e := enterTenant(t, f, home, target)
	for _, route := range []struct {
		path string
		body any
	}{
		{path, map[string]any{"reason": "Inspect a test record"}},
		{"/api/session/tenant", map[string]any{"tenant_id": target}},
	} {
		if res := f.do(t, request{method: "POST", path: route.path, cookie: cookie, body: route.body}); res.Code != 409 {
			t.Fatalf("conflict = %d %s", res.Code, res.Body)
		}
	}
	fail = "admin.tenant.write_started"
	if res := f.do(t, request{method: "POST", path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}}); res.Code != 503 {
		t.Fatalf("write rollback = %d", res.Code)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries WHERE write_until IS NOT NULL`); n != 0 {
		t.Fatal("write did not roll back")
	}
	fail = "admin.tenant.exited"
	if res := f.do(t, request{method: "POST", path: "/api/admin/entry/exit", cookie: cookie}); res.Code != 503 {
		t.Fatalf("exit rollback = %d", res.Code)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM operator_entries WHERE id=$1 AND ended_at IS NULL`, e.ID); n != 1 {
		t.Fatal("exit did not roll back")
	}
	if res := f.do(t, request{method: "POST", path: "/api/auth/logout", cookie: cookie}); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed sign-out = %d %s", res.Code, res.Body)
	}
	if res := f.do(t, request{method: "GET", path: "/api/session", cookie: cookie}); res.Code != 401 {
		t.Fatalf("failed sign-out leaves access: %d", res.Code)
	}
}

func TestEntryRefusalHasOnlySessionQuery(t *testing.T) {
	for _, idle := range []time.Duration{0, time.Minute} {
		t.Run(idle.String(), func(t *testing.T) {
			f, home, target := entryFixture(t, nil)
			cookie, _ := enterTenant(t, f, home, target)
			f.auth.sessions.IdleTimeout = idle
			trace := f.traced(t)
			ran := false
			f.handler = f.auth.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true }))
			for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				res := f.do(t, request{method: method, path: "/api/test", cookie: cookie})
				queries := trace.take()
				if ran || res.Code != http.StatusForbidden || len(queries) != 1 || queries[0] != findSessionSQL {
					t.Fatalf("refusal: handler=%v status=%d queries=%v", ran, res.Code, queries)
				}
			}
		})
	}
}

func TestEntryExitFallback(t *testing.T) {
	for _, membership := range []string{"home", "other", "none"} {
		t.Run(membership, func(t *testing.T) {
			f, home, target := entryFixture(t, nil)
			cookie, e := enterTenant(t, f, home, target)
			var fallback int64
			if membership != "home" {
				exec(t, f.pool, `DELETE FROM memberships WHERE user_id=$1`, e.OperatorID)
			}
			if membership == "other" {
				fallback = queryInt(t, f.pool, `INSERT INTO tenants(name) VALUES('Example fallback') RETURNING id`)
				exec(t, f.pool, `INSERT INTO memberships(tenant_id,user_id,role) VALUES($1,$2,$3)`, fallback, e.OperatorID, f.auth.roles.Default)
			}
			res := f.do(t, request{method: http.MethodPost, path: "/api/admin/entry/exit", cookie: cookie})
			if membership == "none" {
				if res.Code != http.StatusUnauthorized {
					t.Fatalf("exit = %d", res.Code)
				}
				return
			}
			if res.Code != http.StatusOK {
				t.Fatalf("exit = %d %s", res.Code, res.Body)
			}
			body := testkit.DecodeJSON[sessionResponse](t, res)
			if body.Entry != nil || body.User.TenantID == target || !body.User.Operator {
				t.Fatalf("exit = %+v", body)
			}
			if fallback != 0 && body.User.TenantID != fallback {
				t.Fatalf("fallback = %d", body.User.TenantID)
			}
		})
	}
}

func TestEntryTenantStateAndLimits(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	path := fmt.Sprintf("/api/admin/tenants/%d/enter", target)
	exec(t, f.pool, `UPDATE tenants SET state='removing',delete_after=now(),removing_at=now() WHERE id=$1`, target)
	if res := f.do(t, request{method: http.MethodPost, path: path, cookie: home, body: map[string]any{"reason": "Inspect a test record"}}); res.Code != http.StatusNotFound {
		t.Fatalf("removing = %d", res.Code)
	}
	exec(t, f.pool, `UPDATE tenants SET state='marked',removing_at=NULL WHERE id=$1`, target)
	res := f.do(t, request{method: http.MethodPost, path: path, cookie: home, body: map[string]any{"reason": "  Inspect a test record  ", "minutes": 5}})
	if res.Code != http.StatusOK {
		t.Fatalf("marked = %d %s", res.Code, res.Body)
	}
	cookie := sessionCookie(res).Value
	res = f.do(t, request{method: http.MethodPost, path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}})
	wantProblem(t, "marked entry write", res, http.StatusForbidden, "")
	if !strings.HasSuffix(problemOf(t, res).Type, "tenant_marked") {
		t.Fatalf("marked entry write: %s", res.Body)
	}
	exec(t, f.pool, `UPDATE tenants SET state='active',delete_after=NULL WHERE id=$1`, target)
	for _, body := range []any{map[string]any{"reason": "short"}, map[string]any{"reason": "Change a test record", "minutes": 0}, map[string]any{"reason": "Change a test record", "minutes": 16}} {
		if res := f.do(t, request{method: http.MethodPost, path: "/api/admin/entry/write", cookie: cookie, body: body}); res.Code != http.StatusUnprocessableEntity {
			t.Fatalf("write validation = %d", res.Code)
		}
	}
	for _, reason := range []string{"Change a test record", "Change another test record"} {
		res = f.do(t, request{method: http.MethodPost, path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": reason, "minutes": 15}})
		if res.Code != http.StatusOK {
			t.Fatalf("write = %d %s", res.Code, res.Body)
		}
		e := testkit.DecodeJSON[sessionResponse](t, res).Entry
		if e.WriteUntil == nil || !e.WriteUntil.Equal(e.ExpiresAt) {
			t.Fatalf("clamp = %+v", e)
		}
	}
}

func TestEntryDisabledEndsExistingEntry(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	cookie, _ := enterTenant(t, f, home, target)
	a, err := New(f.pool, WithSecureCookie(false), withEnv(map[string]string{"AUTH_RATE_LIMIT": "off"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	mux := http.NewServeMux()
	a.Routes(mux)
	f.handler = a.Middleware()(mux)
	if res := f.do(t, request{method: http.MethodGet, path: "/api/session", cookie: cookie}); res.Code != http.StatusUnauthorized {
		t.Fatalf("disabled entry = %d %s", res.Code, res.Body)
	}
}

func TestEntryWriteModeLogoutEvent(t *testing.T) {
	var names []string
	sink := func(ctx context.Context, q Execer, e Event) error { names = append(names, e.Name); return nil }
	f, home, target := entryFixture(t, sink)
	cookie, _ := enterTenant(t, f, home, target)
	if res := f.do(t, request{method: http.MethodPost, path: "/api/admin/entry/write", cookie: cookie, body: map[string]any{"reason": "Change a test record"}}); res.Code != http.StatusOK {
		t.Fatalf("write start = %d", res.Code)
	}
	names = nil
	if res := f.do(t, request{method: http.MethodPost, path: "/api/auth/logout", cookie: cookie}); res.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", res.Code)
	}
	if got := strings.Join(names, ","); got != "admin.tenant.write,admin.tenant.exited,sign_out" {
		t.Fatalf("logout events = %s", got)
	}
}
