package connect_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/x/connect"
)

func TestConnectRoutesRefuseEntry(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	redirect, err := f.fake.Approve(f.start(f.tt.AdminA, "calendar"), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	callback, err := url.Parse(redirect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET operator=true WHERE id=$1`, f.tt.AdminB.ID); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(f.pool, auth.WithRoles(testRoles), auth.WithEntry(), auth.WithEvents(func(context.Context, auth.Execer, auth.Event) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	routes := []struct{ method, path string }{
		{"POST", connect.SessionPrefix + "calendar/start"},
		{"GET", callback.RequestURI()},
		{"DELETE", connect.SessionPrefix + "connections/" + itoa(id)},
	}
	tokens, revokes, states := f.fake.Calls("/token"), f.fake.Calls("/revoke"), f.count(`SELECT count(*) FROM connect_states`)
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET email=id::text||'@example.com'`); err != nil {
		t.Fatal(err)
	}
	for _, write := range []bool{false, true} {
		cookie := authtest.AsEntry(t, &f.tt, f.tt.AdminB, f.tt.TenantA, write)
		var held *http.Request
		probe := httptest.NewRequestWithContext(t.Context(), "GET", "http://example.com/api/probe", nil)
		probe.AddCookie(cookie)
		a.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { held = r; w.WriteHeader(http.StatusNoContent) })).ServeHTTP(httptest.NewRecorder(), probe)
		if held == nil {
			t.Fatal("the entry session did not load")
		}
		for _, route := range routes {
			t.Run(strconv.FormatBool(write)+"/"+route.method, func(t *testing.T) {
				req := httptest.NewRequestWithContext(held.Context(), route.method, "http://example.com"+route.path, nil)
				rec := httptest.NewRecorder()
				// Test the route wrapper independently of the global rule for read mode.
				f.mux.ServeHTTP(rec, req)
				if rec.Code != 403 || !strings.Contains(rec.Body.String(), "An operator in a tenant cannot do this.") || rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("route = %d %s", rec.Code, rec.Body)
				}
				full := httptest.NewRequestWithContext(t.Context(), route.method, "http://example.com"+route.path, nil)
				full.Header.Set("Content-Type", "application/json")
				full.AddCookie(cookie)
				response := httptest.NewRecorder()
				a.Middleware()(f.mux).ServeHTTP(response, full)
				if response.Code != 403 {
					t.Fatalf("middleware route = %d %s", response.Code, response.Body)
				}
			})
		}
	}
	if f.fake.Calls("/token") != tokens || f.fake.Calls("/revoke") != revokes || f.count(`SELECT count(*) FROM connect_states`) != states || !f.row(id).Exists {
		t.Fatal("a refused route changed the flow or the connection")
	}
	expectStatus(t, f.do(&f.tt.AdminA, routes[0].method, routes[0].path), 200)
	expectStatus(t, f.callback(&f.tt.AdminA, redirect), 303)
	expectStatus(t, f.do(&f.tt.AdminA, routes[2].method, routes[2].path), 200)
}
