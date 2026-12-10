package authtest

import (
	"os"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestTwoTenants(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is not set")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth")))
	roles := auth.Roles{Names: []string{"owner", "clerk", "viewer"}, Admin: "owner", Default: "viewer"}
	// A user of another test comes first, so the IDs of both tables do not start at 1 together.
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (email, password_hash) VALUES ('other@example.test', 'unused')`); err != nil {
		t.Fatal(err)
	}
	f := TwoTenants(t, pool, roles)
	if f.TenantA == 0 || f.TenantB == 0 || f.TenantA == f.TenantB {
		t.Fatalf("tenants = %d and %d", f.TenantA, f.TenantB)
	}
	want := map[string]auth.User{
		"AdminA":  {ID: f.AdminA.ID, Email: "admin-a@example.test", Role: "owner", TenantID: f.TenantA},
		"MemberA": {ID: f.MemberA.ID, Email: "member-a@example.test", Role: "viewer", TenantID: f.TenantA},
		"AdminB":  {ID: f.AdminB.ID, Email: "admin-b@example.test", Role: "owner", TenantID: f.TenantB},
	}
	got := map[string]auth.User{"AdminA": f.AdminA, "MemberA": f.MemberA, "AdminB": f.AdminB}
	for name, user := range got {
		if user != want[name] || user.ID == 0 {
			t.Errorf("%s = %+v, want %+v", name, user, want[name])
		}
		for _, tenant := range []int64{f.TenantA, f.TenantB} {
			if tenant == user.ID {
				t.Errorf("tenant %d equals the ID of %s", tenant, name)
			}
		}
		var role string
		if err := pool.QueryRow(t.Context(), `SELECT role FROM memberships WHERE tenant_id = $1 AND user_id = $2`, user.TenantID, user.ID).Scan(&role); err != nil || role != user.Role {
			t.Errorf("membership of %s = %q (%v), want %q", name, role, err, user.Role)
		}
	}
	var personal int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM tenants WHERE id IN ($1, $2) AND personal_user_id IS NOT NULL`, f.TenantA, f.TenantB).Scan(&personal); err != nil || personal != 0 {
		t.Errorf("personal tenants in the fixture = %d (%v), want 0", personal, err)
	}
	var members int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM memberships WHERE tenant_id IN ($1, $2)`, f.TenantA, f.TenantB).Scan(&members); err != nil || members != 3 {
		t.Errorf("memberships = %d (%v), want 3", members, err)
	}

	AddMember(t, pool, f.TenantB, f.MemberA.ID, "clerk")
	var role string
	if err := pool.QueryRow(t.Context(), `SELECT role FROM memberships WHERE tenant_id = $1 AND user_id = $2`, f.TenantB, f.MemberA.ID).Scan(&role); err != nil || role != "clerk" {
		t.Errorf("AddMember: role = %q (%v), want clerk", role, err)
	}
}
