package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// testClock is the clock of a calendar test. Each date is in 2026 and in the
// real past, so River runs a job of an occurrence at once (ADR 0051 section 7.2).
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(at string) *testClock { return &testClock{t: utc(at)} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Set(at string) { c.SetTime(utc(at)) }

func (c *testClock) SetTime(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// reportArgs are the arguments of a calendar job of the app.
type reportArgs struct {
	At time.Time `json:"at"`
}

func (reportArgs) Kind() string { return "calendar_report" }

func reportAt(occurrence time.Time) reportArgs { return reportArgs{At: occurrence} }

// plainArgs are calendar arguments with no field: only the period of the key
// tells two occurrences apart.
type plainArgs struct{}

func (plainArgs) Kind() string { return "calendar_plain" }

// zoneDigestArgs are the arguments of a calendar job of a tenant.
type zoneDigestArgs struct {
	TenantID int64     `json:"tenant_id"`
	At       time.Time `json:"at"`
}

func (zoneDigestArgs) Kind() string    { return "calendar_digest" }
func (a zoneDigestArgs) Tenant() int64 { return a.TenantID }

func zoneDigestAt(id int64, occurrence time.Time) zoneDigestArgs {
	return zoneDigestArgs{TenantID: id, At: occurrence}
}

// hiddenTenantArgs keep the tenant out of the encoded form (ADR 0051 section 4.10).
type hiddenTenantArgs struct {
	TenantID int64     `json:"-"`
	At       time.Time `json:"at"`
}

func (hiddenTenantArgs) Kind() string    { return "calendar_hidden" }
func (a hiddenTenantArgs) Tenant() int64 { return a.TenantID }

// offlineWorker returns a worker on a pool that never connects.
func offlineWorker(t *testing.T) *jobs.Worker {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://offline@127.0.0.1:1/offline")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w, err := jobs.NewWorker(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func panicText(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

// The types of the tag check (ADR 0051 section 4.9). Each one has the tag
// river:"unique" at another place.
type tagTop struct {
	TenantID int64  `json:"tenant_id"`
	Code     string `json:"code" river:"unique"`
}

func (tagTop) Kind() string    { return "tag_top" }
func (a tagTop) Tenant() int64 { return a.TenantID }

type TagInner struct {
	Code string `json:"code" river:"unique,other"`
}

type tagEmbedded struct {
	TagInner
	TenantID int64 `json:"tenant_id"`
}

func (tagEmbedded) Kind() string    { return "tag_embedded" }
func (a tagEmbedded) Tenant() int64 { return a.TenantID }

type tagPointer struct {
	TenantID int64     `json:"tenant_id"`
	Inner    *TagInner `json:"inner"`
}

func (tagPointer) Kind() string    { return "tag_pointer" }
func (a tagPointer) Tenant() int64 { return a.TenantID }

type tagSlice struct {
	TenantID int64      `json:"tenant_id"`
	Items    []TagInner `json:"items"`
}

func (tagSlice) Kind() string    { return "tag_slice" }
func (a tagSlice) Tenant() int64 { return a.TenantID }

// tagNode holds itself through a pointer. It has no tag.
type tagNode struct {
	TenantID int64               `json:"tenant_id"`
	Next     *tagNode            `json:"next"`
	ByName   map[string]*tagNode `json:"by_name"`
}

func (tagNode) Kind() string    { return "tag_node" }
func (a tagNode) Tenant() int64 { return a.TenantID }

func checkTagPanic(t *testing.T, name, kind, field string, f func()) {
	t.Helper()
	msg := panicText(f)
	if msg == "" {
		t.Errorf("%s(%s) did not panic", name, kind)
		return
	}
	if !strings.Contains(msg, kind) || !strings.Contains(msg, field) || !strings.Contains(msg, `river:"unique"`) {
		t.Errorf("%s(%s): the panic text must name the kind and the field %s: %q", name, kind, field, msg)
	}
}

func checkTagPanics[T jobs.TenantArgs](t *testing.T, field string) {
	t.Helper()
	var zero T
	kind := zero.Kind()
	checkTagPanic(t, "CalendarJob", kind, field, func() {
		jobs.CalendarJob(offlineWorker(t), jobs.Hourly(0), func(time.Time) T { return zero })
	})
	checkTagPanic(t, "CalendarTenants", kind, field, func() {
		jobs.CalendarTenants(offlineWorker(t), jobs.Hourly(0), jobs.AllTenantsIn("UTC"), func(int64, time.Time) T { return zero })
	})
}

func TestCalendarUniqueTag(t *testing.T) {
	t.Parallel()
	checkTagPanics[tagTop](t, "Code")
	checkTagPanics[tagEmbedded](t, "TagInner.Code")
	checkTagPanics[tagPointer](t, "Inner.Code")
	checkTagPanics[tagSlice](t, "Items.Code")

	done := make(chan string, 1)
	go func() {
		done <- panicText(func() {
			w := offlineWorker(t)
			jobs.CalendarJob(w, jobs.Hourly(0), func(time.Time) tagNode { return tagNode{} })
			jobs.CalendarTenants(offlineWorker(t), jobs.Hourly(0), jobs.AllTenantsIn("UTC"), func(int64, time.Time) tagNode { return tagNode{} })
		})
	}()
	select {
	case msg := <-done:
		if msg != "" {
			t.Fatalf("a type that holds itself panicked: %s", msg)
		}
	case <-time.After(waitTimeout):
		t.Fatal("the tag check of a type that holds itself did not end")
	}
}

func TestCalendarRegistrationPanics(t *testing.T) {
	t.Parallel()
	source := jobs.AllTenantsIn("UTC")

	w := offlineWorker(t)
	jobs.CalendarJob(w, jobs.Daily(8, 0), reportAt)
	mustPanic(t, "a second CalendarJob for one kind", func() { jobs.CalendarJob(w, jobs.Hourly(5), reportAt) })
	jobs.CalendarTenants(w, jobs.Daily(8, 0), source, zoneDigestAt)
	mustPanic(t, "a second CalendarTenants for one kind", func() { jobs.CalendarTenants(w, jobs.Hourly(5), source, zoneDigestAt) })
	mustPanic(t, "CalendarJob for the kind of a CalendarTenants", func() {
		jobs.CalendarJob(w, jobs.Hourly(5), func(time.Time) zoneDigestArgs { return zoneDigestArgs{} })
	})

	w = offlineWorker(t)
	mustPanic(t, "CalendarJob with a zero Calendar", func() { jobs.CalendarJob(w, jobs.Calendar{}, reportAt) })
	mustPanic(t, "CalendarJob with nil args", func() { jobs.CalendarJob[reportArgs](w, jobs.Daily(8, 0), nil) })
	mustPanic(t, "CalendarTenants with a zero Calendar", func() { jobs.CalendarTenants(w, jobs.Calendar{}, source, zoneDigestAt) })
	mustPanic(t, "CalendarTenants with nil args", func() { jobs.CalendarTenants[zoneDigestArgs](w, jobs.Daily(8, 0), source, nil) })
	mustPanic(t, "CalendarTenants with a nil source", func() { jobs.CalendarTenants(w, jobs.Daily(8, 0), nil, zoneDigestAt) })
	mustPanic(t, "CalendarTenants with a zone", func() {
		jobs.CalendarTenants(w, jobs.Daily(8, 0).In(time.UTC), source, zoneDigestAt)
	})
	// The calls that panicked added no schedule.
	jobs.CalendarJob(w, jobs.Daily(8, 0), reportAt)
	jobs.CalendarTenants(w, jobs.Daily(8, 0), source, zoneDigestAt)

	// A worker with no registered job starts with no connection.
	w = offlineWorker(t)
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustPanic(t, "CalendarJob after Start", func() { jobs.CalendarJob(w, jobs.Daily(8, 0), reportAt) })
	mustPanic(t, "CalendarTenants after Start", func() { jobs.CalendarTenants(w, jobs.Daily(8, 0), source, zoneDigestAt) })
}

// calWorker returns a worker with the clock c. The River timers of the
// calendar schedules are off unless timers is true.
func calWorker(t *testing.T, pool *pgxpool.Pool, c *testClock, timers bool, opts ...jobs.Option) *jobs.Worker {
	t.Helper()
	opts = append([]jobs.Option{quiet(), jobs.WithClock(c.Now), jobs.WithPollInterval(50 * time.Millisecond)}, opts...)
	w, err := jobs.NewWorker(pool, opts...)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SetCalendarTimers(w, timers)
	return w
}

func insertDue(t *testing.T, w *jobs.Worker, want int) {
	t.Helper()
	n, err := w.InsertDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("InsertDue = %d, want %d", n, want)
	}
}

// occurrences returns the occurrence of each job of the kind calendar_report, sorted.
func occurrences(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	all := tenantOccurrences(t, pool, "calendar_report")
	var out []string
	for _, list := range all {
		out = append(out, list...)
	}
	slices.Sort(out)
	return out
}

// tenantOccurrences returns the occurrences of the jobs of kind for each tenant
// ID, sorted. A job with no tenant is under the ID 0.
func tenantOccurrences(t *testing.T, pool *pgxpool.Pool, kind string) map[int64][]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT coalesce((args->>'tenant_id')::bigint, 0), args->>'at' FROM river_job WHERE kind = $1`, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var at string
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		out[id] = append(out[id], utc(at).UTC().Format(time.RFC3339))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for id := range out {
		slices.Sort(out[id])
	}
	return out
}

func wantOccurrences(t *testing.T, got map[int64][]string, want map[int64][]string) {
	t.Helper()
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("occurrences for each tenant = %v, want %v", got, want)
	}
}

func TestCalendarJobTwoWorkers(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	c := newClock("2026-06-15T07:10:00Z")
	w1, w2 := calWorker(t, pool, c, false), calWorker(t, pool, c, false)
	jobs.CalendarJob(w1, jobs.Hourly(0), reportAt)
	jobs.CalendarJob(w2, jobs.Hourly(0), reportAt)
	insertDue(t, w1, 1)
	insertDue(t, w2, 0)
	if got := occurrences(t, pool); !slices.Equal(got, []string{"2026-06-15T07:00:00Z"}) {
		t.Fatalf("occurrences = %v, want one at 07:00", got)
	}
}

func TestCalendarJobCatchUp(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	c := newClock("2026-06-15T07:10:00Z")
	w := calWorker(t, pool, c, false)
	jobs.CalendarJob(w, jobs.Hourly(0), reportAt)
	insertDue(t, w, 1)
	// The worker misses the occurrences 08:00, 09:00, and 10:00.
	c.Set("2026-06-15T10:30:00Z")
	insertDue(t, w, 1)
	insertDue(t, w, 0)
	if got := occurrences(t, pool); !slices.Equal(got, []string{"2026-06-15T07:00:00Z", "2026-06-15T10:00:00Z"}) {
		t.Fatalf("occurrences = %v, want 07:00 and 10:00 only", got)
	}
}

func TestCalendarJobLimit(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	// 2026-06-15 is a Monday. The occurrence is 08:00 on that date.
	c := newClock("2026-06-16T08:00:00Z")
	w := calWorker(t, pool, c, false)
	jobs.CalendarJob(w, jobs.Weekly(time.Monday, 8, 0), reportAt)
	insertDue(t, w, 0)
	c.SetTime(utc("2026-06-15T08:00:00Z").Add(jobs.CatchUpLimit + time.Second))
	insertDue(t, w, 0)
	c.SetTime(utc("2026-06-15T08:00:00Z").Add(jobs.CatchUpLimit))
	insertDue(t, w, 1)
	if got := occurrences(t, pool); !slices.Equal(got, []string{"2026-06-15T08:00:00Z"}) {
		t.Fatalf("occurrences = %v", got)
	}
}

func TestCalendarJobFinishedStates(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	ctx := context.Background()
	c := newClock("2026-06-15T07:10:00Z")
	w := calWorker(t, pool, c, false)
	jobs.CalendarJob(w, jobs.Hourly(0), reportAt)
	insertDue(t, w, 1)
	for _, state := range []string{"discarded", "cancelled"} {
		if _, err := pool.Exec(ctx, `UPDATE river_job SET state = $1, finalized_at = now() WHERE kind = 'calendar_report'`, state); err != nil {
			t.Fatal(err)
		}
		insertDue(t, w, 0)
	}
	if got := occurrences(t, pool); len(got) != 1 {
		t.Fatalf("occurrences = %v, want one", got)
	}
}

// TestCalendarJobFirstStart proves ADR 0051 section 3.4.
func TestCalendarJobFirstStart(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	c := newClock("2026-06-15T10:00:00Z")
	w := calWorker(t, pool, c, false)
	jobs.CalendarJob(w, jobs.Daily(8, 0), reportAt)
	insertDue(t, w, 1)
	if got := occurrences(t, pool); !slices.Equal(got, []string{"2026-06-15T08:00:00Z"}) {
		t.Fatalf("occurrences = %v, want 08:00", got)
	}
}

// TestCalendarJobOptions proves ADR 0051 section 3.6.
func TestCalendarJobOptions(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	ctx := context.Background()
	c := newClock("2026-06-15T07:10:00Z")
	w := calWorker(t, pool, c, false)
	jobs.CalendarJob(w, jobs.Hourly(0), func(time.Time) plainArgs { return plainArgs{} },
		jobs.RunAt(utc("2026-01-01T00:00:00Z")), jobs.UniqueByArgs(), jobs.Queue("reports"))
	insertDue(t, w, 1)
	// UniqueByArgs with no period would stop the next occurrence, because the
	// arguments are equal.
	c.Set("2026-06-15T08:10:00Z")
	insertDue(t, w, 1)
	insertDue(t, w, 0)
	rows, err := pool.Query(ctx, `SELECT queue, scheduled_at FROM river_job WHERE kind = 'calendar_plain' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Queue string
		At    time.Time
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	want := []row{{"reports", utc("2026-06-15T07:00:00Z")}, {"reports", utc("2026-06-15T08:00:00Z")}}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Queue != want[i].Queue || !got[i].At.Equal(want[i].At) {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	}
}

// TestCalendarJobRuns starts a worker with a clock in the real past and waits
// on a channel that the job function closes (ADR 0051 section 7.2). It uses no sleep.
func TestCalendarJobRuns(t *testing.T) {
	t.Parallel()
	pool := migrated(t)
	c := newClock("2026-06-15T07:10:00Z")
	w := calWorker(t, pool, c, true)
	ran := make(chan struct{})
	var once sync.Once
	var at time.Time
	jobs.Register(w, func(_ context.Context, job jobs.Job[reportArgs]) error {
		once.Do(func() {
			at = job.Args.At
			close(ran)
		})
		return nil
	})
	jobs.CalendarJob(w, jobs.Hourly(0), reportAt)
	startWorker(t, w)
	select {
	case <-ran:
		if !at.Equal(utc("2026-06-15T07:00:00Z")) {
			t.Fatalf("the job ran for %s, want 07:00", at)
		}
	case <-time.After(waitTimeout):
		t.Fatal("the leader did not insert the job of the last occurrence")
	}
}

// fanOuts returns a channel that gets one value after each commit of a fan-out job of w.
func fanOuts(w *jobs.Worker) <-chan struct{} {
	ch := make(chan struct{}, 64)
	jobs.SetAfterFanOutCommit(w, func() error {
		ch <- struct{}{}
		return nil
	})
	return ch
}

func waitFanOuts(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-ch:
		case <-time.After(waitTimeout):
			t.Fatalf("fan-out job %d of %d did not commit", i+1, n)
		}
	}
}

func digestWorker(t *testing.T, pool *pgxpool.Pool, c *testClock, timers bool, opts ...jobs.Option) *jobs.Worker {
	t.Helper()
	w := calWorker(t, pool, c, timers, opts...)
	jobs.RegisterTenant(w, func(context.Context, int64, jobs.Job[zoneDigestArgs]) error { return nil })
	return w
}

func fixedZones(zones ...jobs.TenantZone) jobs.TenantZoneSource {
	return func(context.Context, pgx.Tx) ([]jobs.TenantZone, error) { return zones, nil }
}

// TestCalendarTenantsZones is the tenant fan-out with two zones (ADR 0051 sections 5.3 and 7.5).
func TestCalendarTenantsZones(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	// The tick is 07:00, so the window ends at 07:15.
	c := newClock("2026-06-15T06:59:59Z")
	w := digestWorker(t, pool, c, false)
	done := fanOuts(w)
	jobs.CalendarTenants(w, jobs.Hourly(0), fixedZones(
		jobs.TenantZone{TenantID: f.TenantA, Zone: "Asia/Kathmandu"},
		jobs.TenantZone{TenantID: f.TenantB, Zone: "Europe/Berlin"},
	), zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	want := map[int64][]string{
		// Kathmandu is UTC+05:45: the hour starts at a quarter past in UTC.
		f.TenantA: {"2026-06-15T06:15:00Z", "2026-06-15T07:15:00Z"},
		f.TenantB: {"2026-06-15T06:00:00Z", "2026-06-15T07:00:00Z"},
	}
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), want)

	// A second fan-out job with the same to and the same clock inserts none.
	if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, max_attempts) VALUES ('jobs_calendar_fanout', '{"kind": "calendar_digest", "to": "2026-06-15T07:15:00Z"}', 5)`); err != nil {
		t.Fatal(err)
	}
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), want)
	if n := countKind(t, pool, "jobs_calendar_fanout"); n != 2 {
		t.Fatalf("%d fan-out jobs, want 2", n)
	}
}

// TestCalendarTenantsSameOccurrence proves that the key holds the tenant, and
// that the fan-out job has the arguments of ADR 0051 section 5.2.
func TestCalendarTenantsSameOccurrence(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	c := newClock("2026-06-15T06:59:59Z")
	w := digestWorker(t, pool, c, false)
	done := fanOuts(w)
	// The due occurrence of yesterday is older than the limit. The occurrence ahead is 07:00.
	jobs.CalendarTenants(w, jobs.Daily(7, 0), jobs.AllTenantsIn("UTC"), zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
		f.TenantB: {"2026-06-15T07:00:00Z"},
	})

	var raw []byte
	var scheduled time.Time
	if err := pool.QueryRow(ctx, `SELECT args, scheduled_at FROM river_job WHERE kind = 'jobs_calendar_fanout'`).Scan(&raw, &scheduled); err != nil {
		t.Fatal(err)
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"kind": "calendar_digest", "to": "2026-06-15T07:15:00Z"}; !maps.Equal(args, want) {
		t.Fatalf("fan-out arguments = %v, want %v", args, want)
	}
	if !scheduled.Equal(utc("2026-06-15T07:00:00Z")) {
		t.Fatalf("the fan-out job is scheduled at %s, want the tick 07:00", scheduled)
	}
}

// TestCalendarTenantsRestart is a restart in the last quarter of an hour
// (ADR 0051 section 5.3, finding 6 of the review). The leader inserts the
// fan-out job of the start.
func TestCalendarTenantsRestart(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, max_attempts, state, finalized_at)
		VALUES ('jobs_calendar_fanout', '{"kind": "calendar_digest", "to": "2026-06-15T06:45:00Z"}', 5, 'completed', now())`); err != nil {
		t.Fatal(err)
	}
	c := newClock("2026-06-15T07:50:00Z")
	w := digestWorker(t, pool, c, true)
	done := fanOuts(w)
	jobs.CalendarTenants(w, jobs.Hourly(0), jobs.AllTenantsIn("UTC"), zoneDigestAt)
	startWorker(t, w)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z", "2026-06-15T08:00:00Z"},
		f.TenantB: {"2026-06-15T07:00:00Z", "2026-06-15T08:00:00Z"},
	})
}

// TestCalendarTenantsOverdue runs fan-out jobs that waited in the queue
// (ADR 0051 section 5.10, finding 7).
func TestCalendarTenantsOverdue(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	c := newClock("2026-06-15T05:00:00Z")
	w := digestWorker(t, pool, c, false, jobs.WithQueue(jobs.DefaultQueue, 1))
	done := fanOuts(w)
	jobs.CalendarTenants(w, jobs.Hourly(0), jobs.AllTenantsIn("UTC"), zoneDigestAt)
	// The ticks 05:00 to 07:30 give the to values 05:15 to 07:45.
	ticks := 0
	for at := utc("2026-06-15T05:00:00Z"); !at.After(utc("2026-06-15T07:30:00Z")); at = at.Add(15 * time.Minute) {
		c.Set(at.Format(time.RFC3339))
		insertDue(t, w, 1)
		ticks++
	}
	c.Set("2026-06-15T07:50:00Z")
	startWorker(t, w)
	waitFanOuts(t, done, ticks)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
		f.TenantB: {"2026-06-15T07:00:00Z"},
	})
	if n := countKind(t, pool, "calendar_digest"); n != 2 {
		t.Fatalf("%d tenant jobs, want 2", n)
	}
}

// TestCalendarTenantsNewTenant proves that a tenant that the source returns for
// the first time after its occurrence gets no late job (ADR 0051 section 5.3).
func TestCalendarTenantsNewTenant(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	c := newClock("2026-06-15T07:05:00Z")
	w := digestWorker(t, pool, c, false)
	done := fanOuts(w)
	var both atomic.Bool
	jobs.CalendarTenants(w, jobs.Hourly(0), func(context.Context, pgx.Tx) ([]jobs.TenantZone, error) {
		out := []jobs.TenantZone{{TenantID: f.TenantA, Zone: "UTC"}}
		if both.Load() {
			out = append(out, jobs.TenantZone{TenantID: f.TenantB, Zone: "UTC"})
		}
		return out, nil
	}, zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	both.Store(true)
	c.Set("2026-06-15T07:20:00Z")
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
	})
}

// lockedBuffer is a log sink for more than one goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestCalendarTenantsBadZones proves ADR 0051 section 5.6.
func TestCalendarTenantsBadZones(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	const marker = "Marker/Zone_7f3c9e"
	var logs lockedBuffer
	c := newClock("2026-06-15T07:05:00Z")
	w := digestWorker(t, pool, c, false, jobs.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	done := fanOuts(w)
	bad := []int64{f.TenantB + 1, f.TenantB + 2, f.TenantB + 3}
	jobs.CalendarTenants(w, jobs.Hourly(0), fixedZones(
		jobs.TenantZone{TenantID: f.TenantA, Zone: "Europe/Berlin"},
		// A repeated tenant gets its occurrence one time.
		jobs.TenantZone{TenantID: f.TenantA, Zone: "Europe/Berlin"},
		jobs.TenantZone{TenantID: bad[0], Zone: marker},
		jobs.TenantZone{TenantID: bad[1], Zone: ""},
		jobs.TenantZone{TenantID: bad[2], Zone: "Local"},
	), zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
	})
	out := logs.String()
	if strings.Contains(out, marker) || strings.Contains(out, "Marker") {
		t.Fatalf("the log holds the zone text:\n%s", out)
	}
	var warnings []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, "skip a tenant of a calendar schedule") {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != len(bad) {
		t.Fatalf("%d warnings, want %d:\n%s", len(warnings), len(bad), out)
	}
	for i, id := range bad {
		line := warnings[i]
		if !strings.Contains(line, fmt.Sprintf("tenant_id=%d", id)) || !strings.Contains(line, "kind=calendar_digest") || strings.Contains(line, "Local") {
			t.Errorf("warning %d must hold the tenant %d and the kind, and no zone text: %s", i, id, line)
		}
	}
}

// fanOutState returns the state and the errors of the only fan-out job.
func fanOutState(t *testing.T, pool *pgxpool.Pool) (state, errs string) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `SELECT state, coalesce(errors::text, '') FROM river_job WHERE kind = 'jobs_calendar_fanout'`).Scan(&state, &errs)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return state, errs
}

// TestCalendarTenantsHiddenTenant proves ADR 0051 section 4.10.
func TestCalendarTenantsHiddenTenant(t *testing.T) {
	t.Parallel()
	pool, _ := tenantDB(t)
	c := newClock("2026-06-15T07:05:00Z")
	w := calWorker(t, pool, c, false)
	jobs.RegisterTenant(w, func(context.Context, int64, jobs.Job[hiddenTenantArgs]) error { return nil })
	jobs.CalendarTenants(w, jobs.Hourly(0), jobs.AllTenantsIn("UTC"), func(id int64, occurrence time.Time) hiddenTenantArgs {
		return hiddenTenantArgs{TenantID: id, At: occurrence}
	})
	startWorker(t, w)
	insertDue(t, w, 1)
	var state, errs string
	waitUntil(t, "the fan-out job fails", func() bool {
		state, errs = fanOutState(t, pool)
		return errs != ""
	})
	if !strings.Contains(errs, "calendar_hidden") || !strings.Contains(errs, "must hold the tenant") || !strings.Contains(errs, "Try: ") {
		t.Fatalf("the error must name the kind and the tenant check, and end with a Try line: %s", errs)
	}
	if state == "completed" {
		t.Fatal("the fan-out job is completed")
	}
	if n := countKind(t, pool, "calendar_hidden"); n != 0 {
		t.Fatalf("%d tenant jobs exist, want 0", n)
	}
}

// TestCalendarTenantsFailedWindow proves ADR 0051 sections 6.4 and 6.5: a
// fan-out job that fails each try is discarded, and the next tick covers its window.
func TestCalendarTenantsFailedWindow(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	c := newClock("2026-06-15T07:05:00Z")
	w := digestWorker(t, pool, c, false)
	done := fanOuts(w)
	var fail atomic.Bool
	fail.Store(true)
	all := jobs.AllTenantsIn("UTC")
	jobs.CalendarTenants(w, jobs.Hourly(0), func(ctx context.Context, tx pgx.Tx) ([]jobs.TenantZone, error) {
		if fail.Load() {
			return nil, errors.New("the tenant list is broken")
		}
		return all(ctx, tx)
	}, zoneDigestAt)
	startWorker(t, w)
	// The fan-out job of the tick 07:00 has one attempt, so River discards it.
	if _, err := pool.Exec(ctx, `INSERT INTO river_job (kind, args, max_attempts, scheduled_at) VALUES ('jobs_calendar_fanout', '{"kind": "calendar_digest", "to": "2026-06-15T07:15:00Z"}', 1, '2026-06-15T07:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the fan-out job is discarded", func() bool {
		state, _ := fanOutState(t, pool)
		return state == "discarded"
	})
	if n := countKind(t, pool, "calendar_digest"); n != 0 {
		t.Fatalf("%d tenant jobs after the failed fan-out, want 0", n)
	}
	fail.Store(false)
	c.Set("2026-06-15T07:20:00Z")
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
		f.TenantB: {"2026-06-15T07:00:00Z"},
	})
}

// TestCalendarTenantsLimit proves that with no completed fan-out job the
// window is bounded by CatchUpLimit (ADR 0051 section 6.4).
func TestCalendarTenantsLimit(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	c := newClock("2026-06-15T07:50:00Z")
	w := digestWorker(t, pool, c, false)
	done := fanOuts(w)
	jobs.CalendarTenants(w, jobs.Daily(8, 0), fixedZones(
		jobs.TenantZone{TenantID: f.TenantA, Zone: "UTC"},
		jobs.TenantZone{TenantID: f.TenantB, Zone: "Europe/London"},
	), zoneDigestAt)
	startWorker(t, w)
	insertDue(t, w, 1)
	waitFanOuts(t, done, 1)
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		// The due occurrence of tenant A is 23 hours and 50 minutes old.
		f.TenantA: {"2026-06-15T08:00:00Z"},
		// 08:00 in London in summer is 07:00 in UTC.
		f.TenantB: {"2026-06-15T07:00:00Z"},
	})
}

// TestCalendarTenantsAfterCommit proves ADR 0047 section 4.2 for the calendar
// fan-out: an error after the commit does not run the fan-out job again.
func TestCalendarTenantsAfterCommit(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	c := newClock("2026-06-15T07:05:00Z")
	w := digestWorker(t, pool, c, false)
	var calls atomic.Int32
	committed := make(chan struct{}, 4)
	jobs.SetAfterFanOutCommit(w, func() error {
		calls.Add(1)
		committed <- struct{}{}
		return errors.New("an error after the commit")
	})
	jobs.CalendarTenants(w, jobs.Hourly(0), jobs.AllTenantsIn("UTC"), zoneDigestAt)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	insertDue(t, w, 1)
	waitFanOuts(t, committed, 1)
	// Stop waits for the job to finish, so River has handled its error.
	stop, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	if err := w.Stop(stop); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempt int
	if err := pool.QueryRow(ctx, `SELECT state, attempt FROM river_job WHERE kind = 'jobs_calendar_fanout'`).Scan(&state, &attempt); err != nil {
		t.Fatal(err)
	}
	if state != "completed" || attempt != 1 || calls.Load() != 1 {
		t.Fatalf("fan-out job: state %s, attempt %d, runs %d, want completed after 1 run", state, attempt, calls.Load())
	}
	wantOccurrences(t, tenantOccurrences(t, pool, "calendar_digest"), map[int64][]string{
		f.TenantA: {"2026-06-15T07:00:00Z"},
		f.TenantB: {"2026-06-15T07:00:00Z"},
	})
}

func TestAllTenantsIn(t *testing.T) {
	t.Parallel()
	pool, f := tenantDB(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	got, err := jobs.AllTenantsIn("Europe/Berlin")(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	want := []jobs.TenantZone{{TenantID: f.TenantA, Zone: "Europe/Berlin"}, {TenantID: f.TenantB, Zone: "Europe/Berlin"}}
	if !slices.Equal(got, want) {
		t.Fatalf("AllTenantsIn = %v, want %v", got, want)
	}

	bare := migrated(t)
	tx2, err := bare.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	_, err = jobs.AllTenantsIn("UTC")(ctx, tx2)
	if err == nil || !strings.Contains(err.Error(), "auth") || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("AllTenantsIn without the table tenants: %v", err)
	}
}
