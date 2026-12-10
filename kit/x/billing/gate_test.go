package billing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
)

func TestRequire(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	free := f.user("free@example.com", "")
	pro := f.user("paid@example.com", "")
	f.subscribe(f.tenant(pro), "pro_monthly")
	f.drain()
	reads := 0
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Has reuses the entitlement that Require read.
		ok, err := f.svc.Has(r.Context(), "export")
		if err != nil || !ok {
			t.Errorf("Has(export) = %t, %v", ok, err)
		}
		reads++
		w.WriteHeader(http.StatusNoContent)
	})
	h := f.svc.Require("basic", "export")(inner)
	serve := func(h http.Handler) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil))
		return w
	}
	if w := serve(h); w.Code != http.StatusUnauthorized {
		t.Fatalf("no user: %d", w.Code)
	}
	// A user with no active tenant has no plan.
	expect(t, serve(authtest.As(h, pro)), http.StatusUnauthorized)
	w := serve(authtest.AsMember(h, free, f.tenant(free), ""))
	expect(t, w, http.StatusPaymentRequired)
	out := decode(t, w)
	if out["type"] != "plan_required" || out["feature"] != "export" || out["status"] != float64(402) {
		t.Fatalf("problem = %v", out)
	}
	if detail, _ := out["detail"].(string); detail != `Your plan does not include the feature "export". Try: upgrade the plan on /pricing.` {
		t.Fatalf("detail = %q", detail)
	}
	if w := serve(authtest.AsMember(h, pro, f.tenant(pro), "")); w.Code != http.StatusNoContent || reads != 1 {
		t.Fatalf("pro: %d, %d reads", w.Code, reads)
	}
	// The plan belongs to the tenant, not to the user: the paying user in the
	// tenant of the free user has the free plan.
	authtest.AddMember(t, f.pool, f.tenant(free), pro, "staff")
	expect(t, serve(authtest.AsMember(h, pro, f.tenant(free), "staff")), http.StatusPaymentRequired)
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE billing_entitlements RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	expect(t, serve(authtest.AsMember(h, pro, f.tenant(pro), "")), http.StatusInternalServerError)
}

// TestRequireTenants checks the entitlement of each member of a tenant, for a
// session and for an API key (ADR 0043 section 12.4).
func TestRequireTenants(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	fx := authtest.TwoTenants(t, f.pool, testRoles())
	f.subscribe(fx.TenantA, "pro_monthly")
	f.drain()
	mux := http.NewServeMux()
	mux.Handle("GET /api/export", f.svc.Require("export")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	h := httpx.Chain(mux, f.auth.Middleware(), f.keys.Middleware())
	serve := func(h http.Handler, bearer string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "http://api.test/api/export", nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for name, tc := range map[string]struct {
		u    auth.User
		want int
	}{
		"admin of A":  {fx.AdminA, http.StatusNoContent},
		"member of A": {fx.MemberA, http.StatusNoContent},
		"admin of B":  {fx.AdminB, http.StatusPaymentRequired},
	} {
		if w := serve(authtest.AsMember(h, tc.u.ID, tc.u.TenantID, tc.u.Role), ""); w.Code != tc.want {
			t.Errorf("%s with a session: %d, want %d", name, w.Code, tc.want)
		}
	}
	key := func(u auth.User) string {
		t.Helper()
		_, token, err := f.keys.Create(t.Context(), u.ID, apikeys.CreateInput{TenantID: u.TenantID, Name: "export", Scope: apikeys.ScopeRead})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	if w := serve(h, key(fx.MemberA)); w.Code != http.StatusNoContent {
		t.Errorf("a key of tenant A: %d %s", w.Code, w.Body)
	}
	if w := serve(h, key(fx.AdminB)); w.Code != http.StatusPaymentRequired {
		t.Errorf("a key of tenant B: %d %s", w.Code, w.Body)
	}
}

func TestHas(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("has@example.com", "")
	tenant := f.tenant(uid)
	ctx := auth.WithUser(t.Context(), auth.User{ID: uid, TenantID: tenant})
	for feature, want := range map[string]bool{"basic": true, "export": false, "none": false} {
		if got, err := f.svc.Has(ctx, feature); err != nil || got != want {
			t.Errorf("Has(%s) = %t, %v", feature, got, err)
		}
	}
	if got, err := f.svc.Has(context.Background(), "basic"); err != nil || got {
		t.Errorf("Has without a user = %t, %v", got, err)
	}
	if got, err := f.svc.Has(auth.WithUser(t.Context(), auth.User{ID: uid}), "basic"); err != nil || got {
		t.Errorf("Has without a tenant = %t, %v", got, err)
	}
	if _, err := f.svc.Entitlement(t.Context(), 99999); !errors.Is(err, ErrTenantNotFound) {
		t.Errorf("Entitlement of a missing tenant: %v", err)
	}
	// A stored plan that is no longer declared falls back to the default plan.
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO billing_entitlements(tenant_id,plan,features,status) VALUES($1,'gold','{gold}','active')`, tenant); err != nil {
		t.Fatal(err)
	}
	if e := f.entitlement(tenant); e.Plan != "free" || e.Status != "" || len(e.Features) != 1 {
		t.Fatalf("undeclared plan = %+v", e)
	}
}
