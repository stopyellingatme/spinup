package billing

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

func TestBillingRoutesRefuseEntry(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	fx := authtest.TwoTenants(t, f.pool, testRoles())
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET operator=true WHERE id=$1`, fx.AdminB.ID); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(f.pool, auth.WithRoles(testRoles()), auth.WithEntry(), auth.WithEvents(func(context.Context, auth.Execer, auth.Event) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	mux := http.NewServeMux()
	f.svc.Routes(a)(mux)
	routes := []struct{ path, body string }{
		{"/checkout", `{"price":"pro_monthly"}`},
		{"/portal", `{}`},
		{"/sync", `{"session_id":"cs_sample"}`},
	}
	before := len(f.fake.Requests())
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET email=id::text||'@example.com'`); err != nil {
		t.Fatal(err)
	}
	fx.AdminA.Email = strconv.FormatInt(fx.AdminA.ID, 10) + "@example.com"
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
			t.Run(strconv.FormatBool(write)+route.path, func(t *testing.T) {
				req := httptest.NewRequestWithContext(held.Context(), "POST", "http://example.com"+SessionPrefix+route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				// Test the route wrapper independently of the global rule for read mode.
				mux.ServeHTTP(rec, req)
				if rec.Code != 403 || !strings.Contains(rec.Body.String(), "An operator in a tenant cannot do this.") || rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("route = %d %s", rec.Code, rec.Body)
				}
				full := httptest.NewRequestWithContext(t.Context(), "POST", "http://example.com"+SessionPrefix+route.path, strings.NewReader(route.body))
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
	if got := len(f.fake.Requests()); got != before {
		t.Fatalf("refused routes made %d vendor calls", got-before)
	}
	member := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "POST", "http://example.com"+SessionPrefix+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.Middleware()(authtest.AsUser(mux, fx.AdminA)).ServeHTTP(rec, req)
		expect(t, rec, 200)
		return rec
	}
	rec := member("/checkout", routes[0].body)
	target, _ := decode(t, rec)["url"].(string)
	session := target[strings.LastIndex(target, "/")+1:]
	if _, err := f.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	member("/portal", `{}`)
	member("/sync", `{"session_id":"`+session+`"}`)
}
