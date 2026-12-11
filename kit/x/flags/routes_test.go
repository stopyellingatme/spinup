package flags

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
)

func routeFixture(t *testing.T, s *Store, f *Flags) http.Handler {
	t.Helper()
	a, err := auth.New(s.pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(t.Context()) })
	mux := http.NewServeMux()
	s.Routes(a)(mux)
	return f.Middleware()(mux)
}

// routeOperator is the role argument of routeRequest for a user with the
// operator mark and the default role.
const routeOperator = "operator"

func routeRequest(h http.Handler, method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	switch role {
	case "":
	case routeOperator:
		r = r.WithContext(auth.WithUser(r.Context(), auth.User{ID: 1, Role: "staff", TenantID: 2, Operator: true}))
	default:
		r = r.WithContext(auth.WithUser(r.Context(), auth.User{ID: 1, Role: role, TenantID: 2}))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRoutesPublicAndGuards(t *testing.T) {
	pool := lazyStorePool(t)
	declared := Declared{"public": {Public: true}, "private": {Default: true}}
	f, err := New(WithDeclared(declared))
	if err != nil {
		t.Fatal(err)
	}
	f.Replace(NewSnapshot(declared, map[string]Rule{"public": {Roles: []string{"staff"}}}, time.Now()))
	h := routeFixture(t, NewStore(pool, f, auth.DefaultRoles()), f)
	for _, tc := range []struct{ role, body string }{{"", `{"flags":{"public":false}}`}, {"staff", `{"flags":{"public":true}}`}} {
		w := routeRequest(h, "GET", "/api/flags", "", tc.role)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != tc.body || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("public response: %d %s %v", w.Code, w.Body, w.Header())
		}
	}
	// The admin routes need the operator mark. The admin role does not open them (ADR 0043 section 4.8).
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/admin/flags"},
		{"PUT", "/api/admin/flags/private"},
		{"PUT", "/api/admin/flags/private/users/a%40example.com"},
		{"DELETE", "/api/admin/flags/private/users/a%40example.com"},
		{"PUT", "/api/admin/flags/private/tenants/5"},
		{"DELETE", "/api/admin/flags/private/tenants/5"},
	} {
		for _, tc := range []struct {
			role   string
			status int
		}{{"", 401}, {"staff", 403}, {"manager", 403}} {
			w := routeRequest(h, route.method, route.path, "", tc.role)
			if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s as %q: %d %s", route.method, route.path, tc.role, w.Code, w.Body)
			}
			if tc.status == 403 && !strings.Contains(w.Body.String(), "operator") {
				t.Fatalf("%s %s as %q: %s, want the operator detail", route.method, route.path, tc.role, w.Body)
			}
		}
	}
}

type fakeBearer struct{ user auth.User }

func (b fakeBearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, b.user, nil
}

// A request with an API key never passes an admin route, also when the key
// reports an operator.
func TestRoutesRefuseKeys(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	// The lifecycle middleware reads the tenant state before the route guard.
	pool := flagDB(t, false)
	fx := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	user := fx.AdminA
	user.Operator = true
	declared := Declared{"private": {}}
	f, err := New(WithDeclared(declared))
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithBearer(fakeBearer{user: user}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(t.Context()) })
	mux := http.NewServeMux()
	NewStore(pool, f, auth.DefaultRoles()).Routes(a)(mux)
	h := a.Middleware()(f.Middleware()(mux))
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/admin/flags", ""},
		{"PUT", "/api/admin/flags/private", `{"enabled":true,"roles":[],"percentage":0}`},
		{"PUT", "/api/admin/flags/private/users/a%40example.com", `{"enabled":true}`},
		{"DELETE", "/api/admin/flags/private/users/a%40example.com", ""},
		{"PUT", "/api/admin/flags/private/tenants/5", `{"enabled":true}`},
		{"DELETE", "/api/admin/flags/private/tenants/5", ""},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%s %s with a key: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
		if !strings.Contains(w.Body.String(), "An API key cannot use an operator route.") {
			t.Errorf("%s %s: missing key refusal: %s", tc.method, tc.path, w.Body)
		}
	}
}

func TestRoutesValidation(t *testing.T) {
	pool := lazyStorePool(t)
	s, f, _ := storeFixture(t, pool)
	h := routeFixture(t, s, f)
	for _, tc := range []struct {
		path, body string
		status     int
		contains   string
	}{
		{"/api/admin/flags/missing", `{"enabled":true,"roles":[],"percentage":0}`, 404, `not declared`},
		{"/api/admin/flags/new_checkout", `{"enabled":true,"roles":["bad"],"percentage":0}`, 422, `role`},
		{"/api/admin/flags/new_checkout", `{"enabled":true,"roles":[],"percentage":101}`, 422, `percentage`},
		{"/api/admin/flags/new_checkout", `{"enabled":true}`, 422, `required`},
		{"/api/admin/flags/new_checkout", `{"enabled":true,"roles":[],"percentage":0,"extra":1}`, 400, `valid JSON`},
		{"/api/admin/flags/new_checkout", `{"enabled":true,"enabled":false,"roles":[],"percentage":0}`, 400, `valid JSON`},
		{"/api/admin/flags/new_checkout", `{"enabled":true,"roles":[],"percentage":0,"operators":"yes"}`, 400, `valid JSON`},
	} {
		w := routeRequest(h, "PUT", tc.path, tc.body, routeOperator)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
			t.Errorf("%s: %d %s", tc.body, w.Code, w.Body)
		}
	}
}

func TestRoutesDatabaseWrites(t *testing.T) {
	pool := flagDB(t, false)
	s, f, _ := storeFixture(t, pool)
	if _, err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	storeExec(t, pool, `INSERT INTO users (email, password_hash) VALUES ('target@example.com', 'hash')`)
	h := routeFixture(t, s, f)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"PUT", "/api/admin/flags/new_checkout", `{"enabled":true,"roles":["staff"],"percentage":50}`, 200},
		{"PUT", "/api/admin/flags/new_checkout/users/target%40example.com", `{"enabled":false}`, 200},
		{"DELETE", "/api/admin/flags/new_checkout/users/target%40example.com", "", 204},
		{"PUT", "/api/admin/flags/new_checkout/users/missing%40example.com", `{"enabled":true}`, 422},
		{"GET", "/api/admin/flags", "", 200},
	} {
		w := routeRequest(h, tc.method, tc.path, tc.body, routeOperator)
		if w.Code != tc.status {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}

// tenantFixture is a store with the declared flags synced and the two tenants of authtest.
func tenantFixture(t *testing.T) (*Store, *Flags, http.Handler, authtest.Fixture) {
	t.Helper()
	pool := flagDB(t, false)
	s, f, _ := storeFixture(t, pool)
	if _, err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	fx := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	return s, f, routeFixture(t, s, f), fx
}

func userRequest(h http.Handler, method, path, body string, u auth.User) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(auth.WithUser(r.Context(), u))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A tenant override of tenant A changes the flags of a member of tenant A and
// not the flags of a member of tenant B (ADR 0043 section 1.1).
func TestRoutesTenantIsolation(t *testing.T) {
	s, _, h, fx := tenantFixture(t)
	publicFlags := func(u auth.User) string {
		t.Helper()
		w := userRequest(h, "GET", "/api/flags", "", u)
		if w.Code != 200 {
			t.Fatalf("GET /api/flags as %s: %d %s", u.Email, w.Code, w.Body)
		}
		return strings.TrimSpace(w.Body.String())
	}
	// dark_mode is public and on by default.
	const on, off = `{"flags":{"dark_mode":true}}`, `{"flags":{"dark_mode":false}}`
	if a, b := publicFlags(fx.MemberA), publicFlags(fx.AdminB); a != on || b != on {
		t.Fatalf("before the override: A %s, B %s", a, b)
	}
	if err := s.SetTenant(t.Context(), "dark_mode", fx.TenantA, false); err != nil {
		t.Fatal(err)
	}
	if a, b := publicFlags(fx.MemberA), publicFlags(fx.AdminB); a != off || b != on {
		t.Fatalf("after the override of tenant A: A %s, B %s", a, b)
	}
	// A user override beats the tenant override.
	if err := s.SetUser(t.Context(), "dark_mode", fx.AdminA.Email, true); err != nil {
		t.Fatal(err)
	}
	if a, admin := publicFlags(fx.MemberA), publicFlags(fx.AdminA); a != off || admin != on {
		t.Fatalf("after the user override: member A %s, admin A %s", a, admin)
	}
	if err := s.ClearTenant(t.Context(), "dark_mode", fx.TenantA); err != nil {
		t.Fatal(err)
	}
	if a := publicFlags(fx.MemberA); a != on {
		t.Fatalf("after the clear: A %s", a)
	}
}

func TestRoutesTenantRules(t *testing.T) {
	_, f, h, fx := tenantFixture(t)
	tenantPath := func(key string, id int64) string {
		return "/api/admin/flags/" + key + "/tenants/" + strconv.FormatInt(id, 10)
	}
	put := routeRequest(h, "PUT", tenantPath("new_checkout", fx.TenantA), `{"enabled":true}`, routeOperator)
	if put.Code != 200 {
		t.Fatalf("PUT tenant rule: %d %s", put.Code, put.Body)
	}
	var entry Entry
	if err := json.Unmarshal(put.Body.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if want := []TenantRule{{TenantID: fx.TenantA, TenantName: "Tenant A", Enabled: true}}; !reflect.DeepEqual(entry.TenantRules, want) {
		t.Fatalf("tenant rules = %+v, want %+v", entry.TenantRules, want)
	}
	if r, _ := f.Snapshot().Rule("new_checkout"); !r.Tenants[fx.TenantA] {
		t.Fatalf("the snapshot lacks the tenant rule: %+v", r)
	}
	put = routeRequest(h, "PUT", tenantPath("new_checkout", fx.TenantB), `{"enabled":false}`, routeOperator)
	if put.Code != 200 {
		t.Fatalf("PUT tenant rule B: %d %s", put.Code, put.Body)
	}
	// The rule PUT accepts the operator rule.
	rule := routeRequest(h, "PUT", "/api/admin/flags/new_checkout", `{"enabled":false,"roles":[],"percentage":0,"operators":true}`, routeOperator)
	if rule.Code != 200 || !strings.Contains(rule.Body.String(), `"operators":true`) {
		t.Fatalf("PUT rule with operators: %d %s", rule.Code, rule.Body)
	}
	// A rule PUT without the field keeps the operator rule.
	rule = routeRequest(h, "PUT", "/api/admin/flags/new_checkout", `{"enabled":false,"roles":[],"percentage":5}`, routeOperator)
	if rule.Code != 200 || !strings.Contains(rule.Body.String(), `"operators":true`) {
		t.Fatalf("PUT rule without operators: %d %s", rule.Code, rule.Body)
	}
	list := routeRequest(h, "GET", "/api/admin/flags", "", routeOperator)
	var admin struct {
		Flags []map[string]any `json:"flags"`
	}
	if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &admin) != nil {
		t.Fatalf("GET /api/admin/flags: %d %s", list.Code, list.Body)
	}
	for _, e := range admin.Flags {
		if _, ok := e["operators"]; !ok {
			t.Fatalf("an entry lacks operators: %v", e)
		}
		rules, ok := e["tenant_rules"].([]any)
		if !ok {
			t.Fatalf("an entry lacks tenant_rules: %v", e)
		}
		if e["key"] == "new_checkout" {
			want := []any{
				map[string]any{"tenant_id": float64(fx.TenantA), "tenant_name": "Tenant A", "enabled": true},
				map[string]any{"tenant_id": float64(fx.TenantB), "tenant_name": "Tenant B", "enabled": false},
			}
			if !reflect.DeepEqual(rules, want) || e["operators"] != true {
				t.Fatalf("new_checkout = %v", e)
			}
		} else if len(rules) != 0 {
			t.Fatalf("%v has tenant rules", e["key"])
		}
	}
	del := routeRequest(h, "DELETE", tenantPath("new_checkout", fx.TenantA), "", routeOperator)
	if del.Code != 204 {
		t.Fatalf("DELETE tenant rule: %d %s", del.Code, del.Body)
	}
	if r, _ := f.Snapshot().Rule("new_checkout"); len(r.Tenants) != 1 {
		t.Fatalf("the clear did not refresh: %+v", r)
	}
	// A second clear of a missing rule succeeds.
	if del := routeRequest(h, "DELETE", tenantPath("new_checkout", fx.TenantA), "", routeOperator); del.Code != 204 {
		t.Fatalf("DELETE missing rule: %d %s", del.Code, del.Body)
	}
	for _, tc := range []struct{ method, path, body, contains string }{
		{"PUT", tenantPath("new_checkout", fx.TenantB+1000), `{"enabled":true}`, "tenant"},
		{"DELETE", tenantPath("new_checkout", fx.TenantB+1000), "", "tenant"},
		{"PUT", "/api/admin/flags/new_checkout/tenants/abc", `{"enabled":true}`, "tenant"},
		{"PUT", "/api/admin/flags/new_checkout/tenants/0", `{"enabled":true}`, "tenant"},
		{"PUT", tenantPath("missing", fx.TenantA), `{"enabled":true}`, "not declared"},
		{"DELETE", tenantPath("missing", fx.TenantA), "", "not declared"},
	} {
		w := routeRequest(h, tc.method, tc.path, tc.body, routeOperator)
		if w.Code != 404 || !strings.Contains(w.Body.String(), tc.contains) || !strings.Contains(w.Body.String(), "Try:") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	for _, tc := range []struct{ body string }{{`{}`}, {`{"enabled":true,"extra":1}`}, {`{"enabled":"yes"}`}} {
		w := routeRequest(h, "PUT", tenantPath("new_checkout", fx.TenantA), tc.body, routeOperator)
		if w.Code < 400 || w.Code > 422 {
			t.Errorf("PUT %s: %d %s", tc.body, w.Code, w.Body)
		}
	}
}
