package billing

import (
	"testing"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
)

func TestTenantPlans(t *testing.T) {
	pool := billingDB(t, false)
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	mExec(t, pool, `INSERT INTO billing_entitlements (tenant_id,plan) VALUES ($1,'plan_a'),($2,'plan_b')`, f.TenantA, f.TenantB)
	var third int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO tenants (name) VALUES ('Delta') RETURNING id`).Scan(&third); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	for _, ids := range [][]int64{{f.TenantA, f.TenantB, third}, {f.TenantA}, nil} {
		got, err := s.TenantPlans(t.Context(), pool, ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			want := map[int64]string{f.TenantA: "plan_a", f.TenantB: "plan_b"}[id]
			if got[id] != want {
				t.Errorf("tenant %d: %q, want %q", id, got[id], want)
			}
		}
		if _, ok := got[third]; ok {
			t.Error("an absent entitlement has a key")
		}
		if len(ids) == 0 && len(got) != 0 {
			t.Errorf("empty selection: %v", got)
		}
		if len(ids) == 1 && len(got) != 1 {
			t.Errorf("selection: %v", got)
		}
	}
}
