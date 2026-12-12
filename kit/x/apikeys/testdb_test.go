package apikeys

import (
	"context"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func keyDB(t *testing.T, withAudit bool) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is empty")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Skipf("PostgreSQL is unavailable: %v", err)
	}
	_ = conn.Close(ctx)
	packs := []string{"auth", "apikeys"}
	if withAudit {
		packs = append(packs, "audit")
	}
	fsys := packsql.Kit(t, packs...)
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(fsys))
	// Move the tenant IDs past the user IDs, so a test that mixes the two IDs fails.
	if _, err := pool.Exec(t.Context(), `SELECT setval(pg_get_serial_sequence('tenants', 'id'), 1000)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func dbStore(t *testing.T, pool *pgxpool.Pool, cfg Config, opts ...StoreOption) *Store {
	t.Helper()
	s, err := NewStore(pool, cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// keyUser inserts a user with a personal tenant, as kit auth makes it, and the
// membership role manager in it. It returns the user ID.
func keyUser(t *testing.T, pool *pgxpool.Pool, email string) int64 {
	t.Helper()
	id, _ := keyMember(t, pool, email, "manager")
	return id
}

// keyMember inserts a user with a personal tenant and role as the membership
// role in it. It returns the user ID and the tenant ID.
func keyMember(t *testing.T, pool *pgxpool.Pool, email, role string) (int64, int64) {
	t.Helper()
	var id, tenant int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO users(email,password_hash,role) VALUES($1,'unused',$2) RETURNING id`, email, role).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `INSERT INTO tenants(name,personal_user_id) VALUES($1,$2) RETURNING id`, email, id).Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO memberships(tenant_id,user_id,role) VALUES($1,$2,$3)`, tenant, id, role); err != nil {
		t.Fatal(err)
	}
	return id, tenant
}

// personalTenant returns the personal tenant of the user.
func personalTenant(t *testing.T, pool *pgxpool.Pool, userID int64) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `SELECT id FROM tenants WHERE personal_user_id=$1`, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
