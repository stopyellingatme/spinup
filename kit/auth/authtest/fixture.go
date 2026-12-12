package authtest

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
)

// Fixture is two tenants. Tenant A has two members, tenant B has one. No tenant
// ID equals a user ID of the fixture. The tenants are not personal tenants.
type Fixture struct {
	pool                    *pgxpool.Pool
	TenantA, TenantB        int64
	AdminA, MemberA, AdminB auth.User // ID, Email, Role, and TenantID are set
}

// TwoTenants inserts the users admin-a@example.test, member-a@example.test, and
// admin-b@example.test, the tenants A and B, and their memberships (ADR 0043
// section 4.16). AdminA and AdminB hold roles.Admin. MemberA holds roles.Default.
// The pool needs the auth kit migrations.
func TwoTenants(t testing.TB, pool *pgxpool.Pool, roles auth.Roles) Fixture {
	t.Helper()
	ctx := t.Context()
	insertUser := func(email, role string) auth.User {
		t.Helper()
		u := auth.User{Email: email, Role: role}
		if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, 'unused') RETURNING id`, email).Scan(&u.ID); err != nil {
			t.Fatalf("authtest: insert the user %s: %v\nTry: apply the auth kit migrations to the test database", email, err)
		}
		return u
	}
	f := Fixture{
		pool:    pool,
		AdminA:  insertUser("admin-a@example.test", roles.Admin),
		MemberA: insertUser("member-a@example.test", roles.Default),
		AdminB:  insertUser("admin-b@example.test", roles.Admin),
	}
	// Move the tenant IDs past each user ID, so a test that mixes the two IDs fails.
	if _, err := pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('tenants', 'id'),
    greatest((SELECT coalesce(max(id), 0) FROM tenants), (SELECT coalesce(max(id), 0) FROM users)) + 100)`); err != nil {
		t.Fatalf("authtest: move the tenant IDs: %v\nTry: apply the auth kit migrations to the test database", err)
	}
	insertTenant := func(name string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO tenants (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatalf("authtest: insert the tenant %s: %v\nTry: apply the auth kit migrations to the test database", name, err)
		}
		return id
	}
	f.TenantA, f.TenantB = insertTenant("Tenant A"), insertTenant("Tenant B")
	f.AdminA.TenantID, f.MemberA.TenantID, f.AdminB.TenantID = f.TenantA, f.TenantA, f.TenantB
	for _, u := range []auth.User{f.AdminA, f.MemberA, f.AdminB} {
		AddMember(t, pool, u.TenantID, u.ID, u.Role)
	}
	return f
}

// AddMember adds a membership of the user in the tenant with role.
func AddMember(t testing.TB, pool *pgxpool.Pool, tenantID, userID int64, role string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, tenantID, userID, role); err != nil {
		t.Fatalf("authtest: add the user %d to the tenant %d: %v\nTry: check that the user and the tenant exist and that the user is not a member yet", userID, tenantID, err)
	}
}

// AsMember serves h with userID as the signed-in user, tenantID as the active
// tenant, and role as the role of the membership.
func AsMember(h http.Handler, userID, tenantID int64, role string) http.Handler {
	return AsUser(h, auth.User{ID: userID, Role: role, TenantID: tenantID})
}

// AsOperator serves h with userID as the signed-in user, tenantID as the active
// tenant, and the operator mark.
func AsOperator(h http.Handler, userID, tenantID int64) http.Handler {
	return AsUser(h, auth.User{ID: userID, TenantID: tenantID, Operator: true})
}
