package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

func setTenantState(t *testing.T, pool *pgxpool.Pool, id int64, state string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `UPDATE tenants SET state = $2,
 delete_after = CASE WHEN $2 = 'active' THEN NULL ELSE now() END,
 removing_at = CASE WHEN $2 = 'removing' THEN now() ELSE NULL END WHERE id = $1`, id, state)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRegisterTenantStates(t *testing.T) {
	for _, anyState := range []bool{false, true} {
		for _, state := range []string{"active", "marked", "removing", "gone"} {
			t.Run(fmt.Sprintf("%s/any_%v", state, anyState), func(t *testing.T) {
				t.Parallel()
				pool, f := tenantDB(t)
				tenantID := f.TenantA
				if state == "gone" {
					tenantID = 999999
				} else {
					setTenantState(t, pool, tenantID, state)
				}
				var calls atomic.Int32
				w, err := jobs.NewWorker(pool, quiet(), jobs.WithPollInterval(50*time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
				var opts []jobs.TenantOption
				if anyState {
					opts = append(opts, jobs.AnyTenantState())
				}
				jobs.RegisterTenant(w, func(_ context.Context, id int64, _ jobs.Job[digestArgs]) error {
					if id != tenantID {
						return fmt.Errorf("tenant = %d, want %d", id, tenantID)
					}
					calls.Add(1)
					return nil
				}, opts...)
				startWorker(t, w)
				client, err := jobs.New(pool, quiet())
				if err != nil {
					t.Fatal(err)
				}
				id, err := client.Insert(t.Context(), digestArgs{TenantID: tenantID})
				if err != nil {
					t.Fatal(err)
				}
				want := "completed"
				if !anyState && (state == "removing" || state == "gone") {
					want = "cancelled"
				}
				waitUntil(t, "the tenant job finishes", func() bool {
					var got string
					if err := pool.QueryRow(t.Context(), `SELECT state FROM river_job WHERE id = $1`, id).Scan(&got); err != nil {
						t.Fatal(err)
					}
					return got == want
				})
				wantCalls := int32(1)
				if want == "cancelled" {
					wantCalls = 0
				}
				if got := calls.Load(); got != wantCalls {
					t.Fatalf("calls = %d, want %d", got, wantCalls)
				}
			})
		}
	}
}

func TestTenantSourcesActive(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := t.Context()
	for _, state := range []string{"marked", "removing"} {
		setTenantState(t, pool, f.TenantA, state)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := jobs.AllTenants(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids, []int64{f.TenantB}) {
			t.Errorf("%s: AllTenants = %v", state, ids)
		}
		zones, err := jobs.AllTenantsIn("UTC")(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(zones, []jobs.TenantZone{{TenantID: f.TenantB, Zone: "UTC"}}) {
			t.Errorf("%s: AllTenantsIn = %v", state, zones)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSnooze(t *testing.T) {
	t.Parallel()
	const delay = 200 * time.Millisecond
	var snooze *river.JobSnoozeError
	if err := jobs.Snooze(delay); !errors.As(err, &snooze) || snooze.Duration != delay {
		t.Fatalf("Snooze = %v", err)
	}
	pool := migrated(t)
	w, err := jobs.NewWorker(pool, quiet(), jobs.WithPollInterval(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	type run struct {
		at      time.Time
		attempt int
	}
	calls := make(chan run, 2)
	var count atomic.Int32
	jobs.Register(w, func(_ context.Context, job jobs.Job[tickArgs]) error {
		calls <- run{time.Now(), job.Attempt}
		if count.Add(1) == 1 {
			return jobs.Snooze(delay)
		}
		return nil
	})
	startWorker(t, w)
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Insert(t.Context(), tickArgs{}, jobs.MaxAttempts(1)); err != nil {
		t.Fatal(err)
	}
	next := func() run {
		t.Helper()
		select {
		case r := <-calls:
			return r
		case <-time.After(waitTimeout):
			t.Fatal("the snoozed job did not run")
			return run{}
		}
	}
	first, second := next(), next()
	if elapsed := second.at.Sub(first.at); elapsed < delay {
		t.Fatalf("snooze waited %s, want at least %s", elapsed, delay)
	}
	// River 0.49 does not use a try for a snooze. Both runs have attempt 1.
	if first.attempt != 1 || second.attempt != 1 {
		t.Fatalf("attempts = %d, %d, want 1, 1", first.attempt, second.attempt)
	}
}

func assertTenantMetadata(t *testing.T, pool *pgxpool.Pool, kind string) {
	t.Helper()
	var total, matching int
	err := pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE metadata->'tenant_id' = args->'tenant_id') FROM river_job WHERE kind = $1`, kind).Scan(&total, &matching)
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || total != matching {
		t.Errorf("%s: %d of %d jobs carry tenant metadata", kind, matching, total)
	}
}

func TestTenantMetadata(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	client, err := jobs.New(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := client.Insert(ctx, digestArgs{TenantID: f.TenantA}, func(o *river.InsertOpts) {
		o.Metadata = []byte(`{"tenant_id":999,"marker":"kept"}`)
	}); err != nil {
		t.Fatal(err)
	}
	assertTenantMetadata(t, pool, "tenant_digest")
	var marker string
	if err := pool.QueryRow(ctx, `SELECT metadata->>'marker' FROM river_job WHERE kind = 'tenant_digest'`).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != "kept" {
		t.Fatalf("metadata marker = %q", marker)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := client.InsertTx(ctx, tx, periodArgs{TenantID: f.TenantB}, jobs.Priority(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.FanOutTx(ctx, tx, jobs.AllTenants, digestFor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertTenantMetadata(t, pool, "tenant_period")
	assertTenantMetadata(t, pool, "tenant_digest")
	id, err := client.Insert(ctx, greetArgs{Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	var has bool
	if err := pool.QueryRow(ctx, `SELECT metadata ? 'tenant_id' FROM river_job WHERE id = $1`, id).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has {
		t.Fatal("a job without a tenant has tenant metadata")
	}
}

func TestCalendarTenantMetadata(t *testing.T) {
	t.Parallel()
	pool, _ := tenantDB(t)
	w := digestWorker(t, pool, newClock("2026-06-15T06:59:59Z"), false)
	done := fanOuts(w)
	jobs.CalendarTenants(w, jobs.Daily(7, 0), jobs.AllTenantsIn("UTC"), zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	assertTenantMetadata(t, pool, "calendar_digest")
}

func TestDeleteTenantJobs(t *testing.T) {
	for _, running := range []bool{false, true} {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("running_%v/legacy_%v", running, legacy), func(t *testing.T) {
				t.Parallel()
				pool := migrated(t)
				ctx := t.Context()
				// The metadata and argument paths both include more than one page.
				_, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, metadata, max_attempts, state, finalized_at)
     SELECT 'tenant_digest',
      CASE WHEN old THEN jsonb_build_object('tenant_id', tenant) ELSE '{}'::jsonb END,
      CASE WHEN old THEN '{}'::jsonb ELSE jsonb_build_object('tenant_id', tenant) END,
      5, state::river_job_state,
      CASE WHEN state IN ('cancelled', 'completed', 'discarded') THEN now() ELSE NULL END
     FROM unnest(ARRAY['available','cancelled','completed','discarded','pending','retryable','scheduled']) AS s(state)
     CROSS JOIN generate_series(1, 2) AS a(tenant)
     CROSS JOIN generate_series(1, 145) AS n(num)
     CROSS JOIN unnest(ARRAY[false,true]) AS o(old)`)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, metadata, max_attempts, state)
     VALUES ('tenant_digest', '{"tenant_id":1}', '{"tenant_id":1}', 5, 'available'),
     ('tenant_digest', '{"tenant_id":2}', '{"tenant_id":2}', 5, 'running')`); err != nil {
					t.Fatal(err)
				}
				var keep int64
				if err := pool.QueryRow(ctx, `INSERT INTO river_job (kind, args, metadata, max_attempts, state)
     VALUES ('tenant_digest', '{"tenant_id":1}', '{"tenant_id":1}', 5, 'running') RETURNING id`).Scan(&keep); err != nil {
					t.Fatal(err)
				}
				if running {
					metadata, args := `{"tenant_id":1}`, `{}`
					if legacy {
						metadata, args = `{}`, `{"tenant_id":1}`
					}
					if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, metadata, max_attempts, state) VALUES ('tenant_digest', $1, $2, 5, 'running')`, args, metadata); err != nil {
						t.Fatal(err)
					}
				}
				// This row has no tenant. It also guards against casts of arbitrary argument text.
				if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, max_attempts) VALUES ('greet', '{"tenant_id":"plain"}', 5)`); err != nil {
					t.Fatal(err)
				}
				client, err := jobs.New(pool, quiet())
				if err != nil {
					t.Fatal(err)
				}
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				n, err := client.DeleteTenantJobs(ctx, tx, 1, keep)
				if running {
					if !errors.Is(err, jobs.ErrTenantJobRunning) || n != 0 || !strings.Contains(err.Error(), "\nTry: ") {
						t.Fatalf("delete = %d, %v", n, err)
					}
				} else if err != nil || n != 2031 {
					t.Fatalf("delete = %d, %v, want 2031", n, err)
				}
				// Commit even after an error. The method must have restored all deleted rows.
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				var a, b, kept, plain int
				if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE args->'tenant_id' = '1' OR metadata->'tenant_id' = '1'),
     count(*) FILTER (WHERE args->'tenant_id' = '2' OR metadata->'tenant_id' = '2'),
     count(*) FILTER (WHERE id = $1), count(*) FILTER (WHERE kind = 'greet') FROM river_job`, keep).Scan(&a, &b, &kept, &plain); err != nil {
					t.Fatal(err)
				}
				wantA := 1
				if running {
					wantA = 2033
				}
				if a != wantA || b != 2031 || kept != 1 || plain != 1 {
					t.Fatalf("remaining A/B/keep/plain = %d/%d/%d/%d", a, b, kept, plain)
				}
			})
		}
	}
}
