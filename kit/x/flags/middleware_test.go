package flags

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
)

func TestMiddlewareSubject(t *testing.T) {
	for _, tc := range []struct {
		name string
		user *auth.User
		want Subject
	}{
		{"anonymous", nil, Subject{Anonymous: true}},
		{"member", &auth.User{ID: 42, Email: "a@example.com", Role: "staff", TenantID: 900}, Subject{UserID: 42, TenantID: 900, Role: "staff"}},
		{"operator", &auth.User{ID: 43, Email: "o@example.com", Role: "manager", TenantID: 901, Operator: true}, Subject{UserID: 43, TenantID: 901, Role: "manager", Operator: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFlags(t)
			f.Replace(NewSnapshot(f.Declared(), map[string]Rule{"new_checkout": {Roles: []string{"staff"}, Operators: true}}, time.Time{}))
			h := f.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got, ok := SubjectFrom(r.Context())
				if !ok || got != tc.want || Enabled(r.Context(), "new_checkout") != (tc.user != nil) {
					t.Fatalf("subject = %+v, %v, want %+v, evaluation = %+v", got, ok, tc.want, Evaluate(r.Context(), "new_checkout"))
				}
			}))
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			if tc.user != nil {
				r = r.WithContext(auth.WithUser(r.Context(), *tc.user))
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}

// keyBearer is a bearer authenticator that returns the user of an API key:
// the maker, the role and the tenant of the key, no email, and no operator mark
// (ADR 0043 section 9.4).
type keyBearer struct{}

func (keyBearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, auth.User{ID: 51, Role: "manager", TenantID: 902}, nil
}

// The subject of a request with an API key carries the tenant and the role of the key.
func TestMiddlewareSubjectOfAKey(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	pool := lazyStorePool(t)
	pool.Close()
	a, err := auth.New(pool, auth.WithBearer(keyBearer{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(t.Context()) })
	f := newTestFlags(t)
	f.Replace(NewSnapshot(f.Declared(), map[string]Rule{"new_checkout": {Tenants: map[int64]bool{902: true}}}, time.Time{}))
	called := false
	h := a.Middleware()(f.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		called = true
		got, ok := SubjectFrom(r.Context())
		want := Subject{UserID: 51, TenantID: 902, Role: "manager"}
		if !ok || got != want || !Enabled(r.Context(), "new_checkout") {
			t.Fatalf("subject = %+v, %v, want %+v, evaluation = %+v", got, ok, want, Evaluate(r.Context(), "new_checkout"))
		}
	})))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/flags", nil)
	r.Header.Set("Authorization", "Bearer key")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !called {
		t.Fatal("the handler did not run")
	}
}

func TestMiddlewareKeepsOneSnapshot(t *testing.T) {
	f := newTestFlags(t)
	f.Replace(NewSnapshot(f.Declared(), map[string]Rule{"new_checkout": {}}, time.Time{}))
	calls := 0
	h := f.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		before := Enabled(r.Context(), "new_checkout")
		f.Replace(NewSnapshot(f.Declared(), map[string]Rule{"new_checkout": {Enabled: true}}, time.Time{}))
		after := Enabled(r.Context(), "new_checkout")
		if before != after || before != (calls > 0) {
			t.Fatalf("request %d: before = %v, after = %v", calls, before, after)
		}
		calls++
	}))
	for range 2 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	}
}
