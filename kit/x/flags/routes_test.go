package flags

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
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

type fakeBearer struct{}

func (fakeBearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, auth.User{ID: 1, Role: "manager", TenantID: 2, Operator: true}, nil
}

// A request with an API key never passes an admin route, also when the key
// reports an operator.
func TestRoutesRefuseKeys(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	// A closed pool: a route that passes the guard fails and cannot write.
	pool := lazyStorePool(t)
	pool.Close()
	declared := Declared{"private": {}}
	f, err := New(WithDeclared(declared))
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithBearer(fakeBearer{}))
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
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%s %s with a key: %d %s", tc.method, tc.path, w.Code, w.Body)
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
