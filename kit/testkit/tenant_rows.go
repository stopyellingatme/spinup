package testkit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type tenantRowDigest struct {
	count  int64
	digest string
}

// TenantRows is a snapshot of the rows of one tenant.
type TenantRows struct {
	tenantID int64
	tables   map[string]tenantRowDigest
}

// SnapshotTenant records the count and digest of each tenant table and River jobs.
func SnapshotTenant(t testing.TB, pool *pgxpool.Pool, tenantID int64) TenantRows {
	t.Helper()
	rows, err := tenantDigests(context.Background(), pool, tenantID, false)
	if err != nil {
		t.Fatalf("testkit: SnapshotTenant: cannot read tenant rows: %v\nTry: pass the pool of a test database with the tenant schema", err)
	}
	return TenantRows{tenantID: tenantID, tables: rows}
}

// AssertTenantRemoved checks the removed tenant and the snapshot of the kept tenant.
// For the removed tenant it skips one River row of the kind tenants.remove in the state
// running or completed: the removal job keeps its own row, and River deletes the finished
// row after 24 hours. A second such row, or one in another state, fails the assertion.
// The kept tenant gets no exception.
func AssertTenantRemoved(t testing.TB, pool *pgxpool.Pool, removed int64, kept TenantRows) {
	t.Helper()
	ctx := context.Background()
	gone, err := tenantDigests(ctx, pool, removed, true)
	if err != nil {
		t.Fatalf("testkit: AssertTenantRemoved: cannot read removed tenant rows: %v\nTry: pass the pool of a test database with the tenant schema", err)
		return
	}
	var count int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.tenants WHERE id = $1`, removed).Scan(&count); err != nil {
		t.Fatalf("testkit: AssertTenantRemoved: cannot read table tenants: %v\nTry: apply the tenant migrations to the test database", err)
		return
	}
	if count != 0 {
		t.Errorf("testkit: AssertTenantRemoved: table tenants has %d rows for the removed tenant.\nTry: remove the tenant row", count)
	}
	for table, row := range gone {
		if row.count != 0 {
			t.Errorf("testkit: AssertTenantRemoved: table %s has %d rows for the removed tenant.\nTry: remove the tenant rows", table, row.count)
		}
	}
	current, err := tenantDigests(ctx, pool, kept.tenantID, false)
	if err != nil {
		t.Fatalf("testkit: AssertTenantRemoved: cannot read kept tenant rows: %v\nTry: pass the pool of a test database with the tenant schema", err)
		return
	}
	for table, before := range kept.tables {
		after, ok := current[table]
		if !ok || before != after {
			t.Errorf("testkit: AssertTenantRemoved: table %s changed for the kept tenant (count was %d, now %d).\nTry: preserve the kept tenant rows", table, before.count, after.count)
		}
	}
	for table, after := range current {
		if _, ok := kept.tables[table]; !ok && after.count != 0 {
			t.Errorf("testkit: AssertTenantRemoved: table %s has %d new rows for the kept tenant.\nTry: preserve the kept tenant rows", table, after.count)
		}
	}
}

func tenantDigests(ctx context.Context, pool *pgxpool.Pool, tenantID int64, removed bool) (map[string]tenantRowDigest, error) {
	cat, err := readCatalog(ctx, pool)
	if err != nil {
		return nil, err
	}
	result := make(map[string]tenantRowDigest)
	for _, table := range cat.tables {
		_, tenantTable := cat.tenantColumns[table]
		if !tenantTable && table != "river_job" {
			continue
		}
		where := "tenant_id = $1"
		var arg any = tenantID
		if table == "river_job" {
			where = "(metadata @> $1::jsonb OR args @> $1::jsonb)"
			if removed {
				// The row of the removal job stays until River deletes the finished
				// row (DeleteTenantJobs keeps it, ADR 0056 section 6), so skip at most one.
				where += " AND id IS DISTINCT FROM (SELECT min(j.id) FROM public.river_job j WHERE j.kind = 'tenants.remove' AND j.state::text IN ('running', 'completed') AND (j.metadata @> $1::jsonb OR j.args @> $1::jsonb))"
			}
			arg = fmt.Sprintf(`{"tenant_id":%d}`, tenantID)
		}
		sql := `SELECT count(*), md5(coalesce(string_agg(t::text, E'\n' ORDER BY t::text), '')) FROM public.` + pgx.Identifier{table}.Sanitize() + ` AS t WHERE ` + where
		var row tenantRowDigest
		if err := pool.QueryRow(ctx, sql, arg).Scan(&row.count, &row.digest); err != nil {
			return nil, fmt.Errorf("table %s: %w", table, err)
		}
		result[table] = row
	}
	return result, nil
}
