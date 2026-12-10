package apikeys

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
)

func TestKeyRoutesRefuseEntry(t *testing.T) {
	pool := keyDB(t, false)
	roles := auth.DefaultRoles()
	fx := authtest.TwoTenants(t, pool, roles)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET operator=true WHERE id=$1`, fx.AdminB.ID); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithEntry(), auth.WithEvents(func(context.Context, auth.Execer, auth.Event) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	store := dbStore(t, pool, testConfig())
	key, _, err := store.Create(t.Context(), fx.AdminA.ID, CreateInput{TenantID: fx.TenantA, Name: "sample", Scope: ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store.Routes(a)(mux)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/me/keys", ""},
		{"POST", "/api/me/keys", `{"name":"sample","scope":"read"}`},
		{"DELETE", "/api/me/keys/" + strconv.FormatInt(key.ID, 10), ""},
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET email=id::text||'@example.com'`); err != nil {
		t.Fatal(err)
	}
	for _, write := range []bool{false, true} {
		cookie := authtest.AsEntry(t, &fx, fx.AdminB, fx.TenantA, write)
		var held *http.Request
		probe := httptest.NewRequestWithContext(t.Context(), "GET", "http://example.com/api/probe", nil)
		probe.AddCookie(cookie)
		a.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { held = r; w.WriteHeader(http.StatusNoContent) })).ServeHTTP(httptest.NewRecorder(), probe)
		if held == nil {
			t.Fatal("the entry session did not load")
		}
		for _, route := range routes {
			t.Run(strconv.FormatBool(write)+"/"+route.method, func(t *testing.T) {
				req := httptest.NewRequestWithContext(held.Context(), route.method, "http://example.com"+route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				// Test the route wrapper independently of the global rule for read mode.
				mux.ServeHTTP(rec, req)
				if rec.Code != 403 || !strings.Contains(rec.Body.String(), "An operator in a tenant cannot do this.") || rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("route = %d %s", rec.Code, rec.Body)
				}
				full := httptest.NewRequestWithContext(t.Context(), route.method, "http://example.com"+route.path, strings.NewReader(route.body))
				full.Header.Set("Content-Type", "application/json")
				full.AddCookie(cookie)
				response := httptest.NewRecorder()
				a.Middleware()(mux).ServeHTTP(response, full)
				if response.Code != 403 {
					t.Fatalf("middleware route = %d %s", response.Code, response.Body)
				}
			})
		}
	}
	keys, err := store.List(t.Context(), fx.TenantA, 0)
	if err != nil || len(keys) != 1 || keys[0].RevokedAt != nil {
		t.Fatalf("keys after refusal = %+v, %v", keys, err)
	}
	for i, route := range routes {
		req := httptest.NewRequestWithContext(t.Context(), route.method, "http://example.com"+route.path, strings.NewReader(route.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.Middleware()(authtest.AsUser(mux, fx.AdminA)).ServeHTTP(rec, req)
		if want := []int{200, 201, 204}[i]; rec.Code != want {
			t.Fatalf("member %s = %d %s, want %d", route.method, rec.Code, rec.Body, want)
		}
	}
}
