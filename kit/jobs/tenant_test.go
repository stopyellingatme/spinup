package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

type digestArgs struct {
	TenantID int64 `json:"tenant_id"`
}

func (digestArgs) Kind() string    { return "tenant_digest" }
func (a digestArgs) Tenant() int64 { return a.TenantID }

type periodArgs struct {
	TenantID int64  `json:"tenant_id"`
	Period   string `json:"period"`
}

func (periodArgs) Kind() string    { return "tenant_period" }
func (a periodArgs) Tenant() int64 { return a.TenantID }

var testRoles = auth.Roles{Names: []string{"owner", "viewer"}, Admin: "owner", Default: "viewer"}

// tenantDB returns a pool on a new database with the auth kit migrations, the
// River tables, and the fixture TwoTenants.
func tenantDB(t *testing.T) (*pgxpool.Pool, authtest.Fixture) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is unset. Use the existing PostgreSQL server on port 55433.")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth")))
	var out bytes.Buffer
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(&out)).AfterUp(context.Background(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	return pool, authtest.TwoTenants(t, pool, testRoles)
}

func countKind(t *testing.T, pool *pgxpool.Pool, kind string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM river_job WHERE kind = $1", kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tenantCounts returns the number of jobs of kind for each tenant.
func tenantCounts(t *testing.T, pool *pgxpool.Pool, kind string) map[int64]int {
	t.Helper()
	rows, err := pool.Query(context.Background(), "SELECT (args->>'tenant_id')::bigint, count(*) FROM river_job WHERE kind = $1 GROUP BY 1", kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			t.Fatal(err)
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mustPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic", name)
		}
	}()
	f()
}

func checkNoTenant(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, jobs.ErrNoTenant) {
		t.Fatalf("err = %v, want ErrNoTenant", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "tenant_digest") || !strings.Contains(msg, "\nTry: ") {
		t.Errorf("message must name the kind and end with a Try line: %q", msg)
	}
}

func TestInsertTenantArgs(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	ctx := context.Background()
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{0, -3} {
		_, err := client.Insert(ctx, digestArgs{TenantID: id})
		checkNoTenant(t, err)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.InsertTx(ctx, tx, digestArgs{TenantID: id})
		checkNoTenant(t, err)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := countKind(t, pool, "tenant_digest"); n != 0 {
		t.Fatalf("%d jobs exist after the refused inserts, want 0", n)
	}
	if _, err := client.Insert(ctx, digestArgs{TenantID: 7}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.InsertTx(ctx, tx, digestArgs{TenantID: 8}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := tenantCounts(t, pool, "tenant_digest"); got[7] != 1 || got[8] != 1 || len(got) != 2 {
		t.Fatalf("jobs for each tenant = %v, want one for 7 and one for 8", got)
	}
	if _, err := client.Insert(ctx, greetArgs{Name: "plain"}); err != nil {
		t.Fatalf("plain args: %v", err)
	}
}

func TestRegisterTenant(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	type call struct {
		tenant int64
		args   digestArgs
		actor  audit.Actor
		ok     bool
	}
	calls := make(chan call, 4)
	w, err := jobs.NewWorker(pool, quiet(), jobs.WithPollInterval(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	jobs.RegisterTenant(w, func(ctx context.Context, tenantID int64, job jobs.Job[digestArgs]) error {
		actor, ok := audit.ActorFrom(ctx)
		calls <- call{tenantID, job.Args, actor, ok}
		return nil
	})
	mustPanic(t, "a second RegisterTenant", func() {
		jobs.RegisterTenant(w, func(context.Context, int64, jobs.Job[digestArgs]) error { return nil })
	})
	mustPanic(t, "Register of a tenant kind", func() {
		jobs.Register(w, func(context.Context, jobs.Job[digestArgs]) error { return nil })
	})
	startWorker(t, w)
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Insert(ctx, digestArgs{TenantID: f.TenantA}); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-calls:
		if c.tenant != f.TenantA || c.args.TenantID != f.TenantA {
			t.Fatalf("call = %+v, want the active tenant", c)
		}
		if want := audit.System(audit.SourceJob, "tenant_digest"); !c.ok || c.actor != want {
			t.Fatalf("actor = %+v (%v), want %+v", c.actor, c.ok, want)
		}
	case <-time.After(waitTimeout):
		t.Fatal("the worker did not run the job")
	}

	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO river_job (kind, args, max_attempts) VALUES ('tenant_digest', '{"tenant_id": 0}', 5) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var state string
	waitUntil(t, "the job with no tenant is cancelled", func() bool {
		if err := pool.QueryRow(ctx, `SELECT state FROM river_job WHERE id = $1`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state == "cancelled"
	})
	select {
	case c := <-calls:
		t.Fatalf("the function ran for a job with no tenant: %+v", c)
	default:
	}
}

func TestAllTenants(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := jobs.AllTenants(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{f.TenantA, f.TenantB}; !slices.Equal(got, want) {
		t.Fatalf("AllTenants = %v, want %v", got, want)
	}

	bare := migrated(t)
	tx2, err := bare.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	_, err = jobs.AllTenants(ctx, tx2)
	if err == nil || !strings.Contains(err.Error(), "auth") || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("AllTenants without the table tenants: %v", err)
	}
}

func digestFor(id int64) jobs.TenantArgs { return digestArgs{TenantID: id} }

func TestFanOutTx(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	fan := func(source jobs.TenantSource, commit bool) (int, error) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		n, err := client.FanOutTx(ctx, tx, source, digestFor)
		if err == nil && commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return n, err
	}

	if n, err := fan(jobs.AllTenants, false); err != nil || n != 2 {
		t.Fatalf("FanOutTx before the rollback = %d, %v", n, err)
	}
	if n := countKind(t, pool, "tenant_digest"); n != 0 {
		t.Fatalf("%d jobs exist after the rollback, want 0", n)
	}
	if n, err := fan(jobs.AllTenants, true); err != nil || n != 2 {
		t.Fatalf("FanOutTx = %d, %v, want 2", n, err)
	}
	if got := tenantCounts(t, pool, "tenant_digest"); len(got) != 2 || got[f.TenantA] != 1 || got[f.TenantB] != 1 {
		t.Fatalf("jobs for each tenant = %v", got)
	}

	cause := errors.New("the source failed")
	n, err := fan(func(context.Context, pgx.Tx) ([]int64, error) { return nil, cause }, true)
	if !errors.Is(err, cause) || n != 0 {
		t.Fatalf("FanOutTx with a failing source = %d, %v", n, err)
	}
	n, err = fan(func(context.Context, pgx.Tx) ([]int64, error) { return nil, nil }, true)
	if err != nil || n != 0 {
		t.Fatalf("FanOutTx with no tenant = %d, %v", n, err)
	}
	n, err = fan(func(context.Context, pgx.Tx) ([]int64, error) { return []int64{f.TenantA, 0}, nil }, true)
	if !errors.Is(err, jobs.ErrNoTenant) || n != 0 {
		t.Fatalf("FanOutTx with the tenant 0 = %d, %v", n, err)
	}
	if n := countKind(t, pool, "tenant_digest"); n != 2 {
		t.Fatalf("%d jobs after the failed fan-outs, want 2", n)
	}

	many := make([]int64, 2500)
	for i := range many {
		many[i] = int64(i + 1000)
	}
	n, err = fan(func(context.Context, pgx.Tx) ([]int64, error) { return many, nil }, true)
	if err != nil || n != 2500 {
		t.Fatalf("FanOutTx with 2500 tenants = %d, %v", n, err)
	}
	if n := countKind(t, pool, "tenant_digest"); n != 2502 {
		t.Fatalf("%d jobs, want 2502", n)
	}
}

func TestFanOutUniqueByArgs(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	fan := func(period string) int {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		n, err := client.FanOutTx(ctx, tx, jobs.AllTenants, func(id int64) jobs.TenantArgs {
			return periodArgs{TenantID: id, Period: period}
		}, jobs.UniqueByArgs())
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := fan("2026-12-01"); n != 2 {
		t.Fatalf("first fan-out = %d, want 2", n)
	}
	if n := fan("2026-12-02"); n != 2 {
		t.Fatalf("fan-out of the next period = %d, want 2", n)
	}
	if got := tenantCounts(t, pool, "tenant_period"); got[f.TenantA] != 2 || got[f.TenantB] != 2 {
		t.Fatalf("jobs for each tenant = %v, want 2 each", got)
	}
	if n := fan("2026-12-02"); n != 0 {
		t.Fatalf("repeat fan-out of one period = %d, want 0", n)
	}
	if n := countKind(t, pool, "tenant_period"); n != 4 {
		t.Fatalf("%d jobs after the repeat, want 4", n)
	}
}

// seen collects the tenant IDs that the target function gets.
type seen struct {
	mu  sync.Mutex
	ids map[int64]int
}

func (s *seen) add(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[int64]int{}
	}
	s.ids[id]++
}

func (s *seen) has(ids ...int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if s.ids[id] == 0 {
			return false
		}
	}
	return true
}

func tenantWorker(t *testing.T, pool *pgxpool.Pool, s *seen) *jobs.Worker {
	t.Helper()
	w, err := jobs.NewWorker(pool, quiet(), jobs.WithPollInterval(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	jobs.RegisterTenant(w, func(_ context.Context, tenantID int64, _ jobs.Job[digestArgs]) error {
		s.add(tenantID)
		return nil
	})
	return w
}

func digestArgsFor(id int64) digestArgs { return digestArgs{TenantID: id} }

func TestPeriodicTenants(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	var s seen
	w := tenantWorker(t, pool, &s)
	jobs.PeriodicTenants(w, 700*time.Millisecond, jobs.AllTenants, digestArgsFor)
	mustPanic(t, "a second schedule of one kind", func() {
		jobs.PeriodicTenants(w, time.Hour, jobs.AllTenants, digestArgsFor)
	})
	mustPanic(t, "a second OnStart schedule of one kind", func() {
		jobs.PeriodicTenantsOnStart(w, time.Hour, jobs.AllTenants, digestArgsFor)
	})
	startWorker(t, w)
	mustPanic(t, "PeriodicTenants after Start", func() {
		jobs.PeriodicTenants(w, time.Hour, jobs.AllTenants, func(id int64) periodArgs { return periodArgs{TenantID: id} })
	})
	waitUntil(t, "a job for each tenant", func() bool { return s.has(f.TenantA, f.TenantB) })

	// Each completed fan-out gives one job for each tenant.
	var fanouts int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM river_job WHERE kind = 'jobs_tenant_fanout' AND state = 'completed' AND args->>'kind' = 'tenant_digest'`).Scan(&fanouts); err != nil {
		t.Fatal(err)
	}
	if fanouts < 1 {
		t.Fatalf("%d completed fan-out jobs, want at least 1", fanouts)
	}
	got := tenantCounts(t, pool, "tenant_digest")
	if len(got) != 2 || got[f.TenantA] < fanouts || got[f.TenantB] < fanouts || got[f.TenantA] > fanouts+1 || got[f.TenantA] != got[f.TenantB] {
		t.Fatalf("jobs for each tenant = %v after %d fan-outs", got, fanouts)
	}
}

func TestPeriodicTenantsFailingSource(t *testing.T) {
	t.Parallel()
	pool, _ := tenantDB(t)
	var s seen
	w := tenantWorker(t, pool, &s)
	jobs.PeriodicTenantsOnStart(w, time.Hour, func(context.Context, pgx.Tx) ([]int64, error) {
		return nil, errors.New("the tenant list is broken")
	}, digestArgsFor)
	startWorker(t, w)
	ctx := context.Background()
	waitUntil(t, "the fan-out job fails", func() bool {
		var failures string
		err := pool.QueryRow(ctx, `SELECT coalesce(errors::text, '') FROM river_job WHERE kind = 'jobs_tenant_fanout'`).Scan(&failures)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(failures, "the tenant list is broken")
	})
	if n := countKind(t, pool, "tenant_digest"); n != 0 {
		t.Fatalf("%d target jobs after a failing source, want 0", n)
	}
}

func TestPeriodicTenantsOnStart(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	var s seen
	w := tenantWorker(t, pool, &s)
	jobs.PeriodicTenantsOnStart(w, time.Hour, jobs.AllTenants, digestArgsFor)
	startWorker(t, w)
	waitUntil(t, "a job for each tenant at the start", func() bool { return s.has(f.TenantA, f.TenantB) })
	if n := countKind(t, pool, "jobs_tenant_fanout"); n != 1 {
		t.Fatalf("%d fan-out jobs, want 1", n)
	}
}

// TestFanOutCompletesInTx proves ADR 0047 section 3.2: the fan-out job completes
// in the transaction of its inserts, so an error after the commit does not run it again.
func TestFanOutCompletesInTx(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	var s seen
	w := tenantWorker(t, pool, &s)
	var hookCalls atomic.Int32
	jobs.SetAfterFanOutCommit(w, func() error {
		hookCalls.Add(1)
		return fmt.Errorf("an error after the commit")
	})
	jobs.PeriodicTenantsOnStart(w, time.Hour, jobs.AllTenants, digestArgsFor)
	startWorker(t, w)
	waitUntil(t, "a job for each tenant", func() bool { return s.has(f.TenantA, f.TenantB) })
	ctx := context.Background()
	var state string
	var attempt int
	waitUntil(t, "the fan-out job has its final state", func() bool {
		if err := pool.QueryRow(ctx, `SELECT state, attempt FROM river_job WHERE kind = 'jobs_tenant_fanout'`).Scan(&state, &attempt); err != nil {
			t.Fatal(err)
		}
		return state != "running"
	})
	// Give River time for a retry that must not happen.
	time.Sleep(1500 * time.Millisecond)
	if err := pool.QueryRow(ctx, `SELECT state, attempt FROM river_job WHERE kind = 'jobs_tenant_fanout'`).Scan(&state, &attempt); err != nil {
		t.Fatal(err)
	}
	if state != "completed" || attempt != 1 || hookCalls.Load() != 1 {
		t.Fatalf("fan-out job: state %s, attempt %d, runs %d, want completed after 1 run", state, attempt, hookCalls.Load())
	}
	if got := tenantCounts(t, pool, "tenant_digest"); len(got) != 2 || got[f.TenantA] != 1 || got[f.TenantB] != 1 {
		t.Fatalf("jobs for each tenant = %v, want 1 each", got)
	}
}
