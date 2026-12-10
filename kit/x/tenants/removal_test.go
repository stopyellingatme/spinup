package tenants

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

func dueTenant(t *testing.T, s *Service, id int64) int64 {
	t.Helper()
	if err := s.MarkNow(t.Context(), id, "command:test", "Synthetic removal"); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	return number(t, s.pool, `SELECT id FROM river_job WHERE kind='tenants.remove' AND args->>'tenant_id'=$1 ORDER BY id DESC LIMIT 1`, fmt.Sprint(id))
}

func TestDueScanStopsAccessAndRetriesDiscarded(t *testing.T) {
	p, f := lifecycleDB(t)
	sqlExec(t, p, `CREATE TABLE api_keys(id bigint PRIMARY KEY,tenant_id bigint REFERENCES tenants ON DELETE CASCADE)`)
	sqlExec(t, p, `INSERT INTO api_keys VALUES (1,$1)`, f.TenantA)
	sqlExec(t, p, `INSERT INTO sessions(token,data,expiry,user_id,tenant_id) VALUES ('synthetic','',now()+interval '1 day',$2,$1)`, f.TenantA, f.AdminA.ID)
	sqlExec(t, p, `UPDATE users SET operator=true WHERE id=$1`, f.AdminA.ID)
	authtest.AsEntry(t, &f, f.AdminA, f.TenantA, true)
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
	dueTenant(t, s, f.TenantA)
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='removing' AND removing_at=$2`, f.TenantA, clockStart) != 1 {
		t.Fatal("due state")
	}
	if number(t, p, `SELECT count(*) FROM sessions WHERE tenant_id=$1`, f.TenantA) != 0 || number(t, p, `SELECT count(*) FROM api_keys WHERE tenant_id=$1`, f.TenantA) != 0 {
		t.Fatal("access remained")
	}
	if number(t, p, `SELECT count(*) FROM operator_entries WHERE tenant_id=$1 AND ended_at=$2 AND end_cause='tenant_removed'`, f.TenantA, clockStart) != 1 {
		t.Fatal("entry remained open")
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE action='tenant.removing' AND tenant_id=$1`, f.TenantA) != 1 {
		t.Fatal("removing event")
	}
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM river_job WHERE kind='tenants.remove'`) != 1 {
		t.Fatal("duplicate job")
	}
	sqlExec(t, p, `UPDATE river_job SET state='discarded',finalized_at=now() WHERE kind='tenants.remove'`)
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM river_job WHERE kind='tenants.remove'`) != 2 {
		t.Fatal("discarded job was not replaced")
	}
	if number(t, p, `SELECT count(*) FROM river_job WHERE kind='tenants.remove' AND max_attempts=10 AND metadata->>'tenant_id'=$1`, fmt.Sprint(f.TenantA)) != 2 {
		t.Fatal("job contract")
	}
}

type blockArgs struct {
	TenantID int64 `json:"tenant_id"`
}

func (blockArgs) Kind() string    { return "test.block" }
func (a blockArgs) Tenant() int64 { return a.TenantID }

func TestDrainWaitsForDeadlineAndRunningJob(t *testing.T) {
	p, f := lifecycleDB(t)
	now := clockStart
	s := service(t, p, WithClock(func() time.Time { return now }))
	calls := 0
	s.AddHook(Hook{Name: "app.cleanup", Run: func(context.Context, int64) error { calls++; return nil }})
	started, release := make(chan struct{}), make(chan struct{})
	w, err := jobs.NewWorker(p, jobs.WithQueue("blocks", 1), jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	jobs.RegisterTenant(w, func(ctx context.Context, _ int64, _ jobs.Job[blockArgs]) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
	c, err := jobs.New(p)
	if err != nil {
		t.Fatal(err)
	}
	blocking, err := c.Insert(t.Context(), blockArgs{f.TenantA}, jobs.Queue("blocks"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("block job did not start")
	}
	job := dueTenant(t, s, f.TenantA)
	var snooze *river.JobSnoozeError
	if err := s.remove(t.Context(), f.TenantA, job); !errors.As(err, &snooze) || snooze.Duration != 5*time.Minute || calls != 0 {
		t.Fatalf("drain: %v calls=%d", err, calls)
	}
	now = now.Add(5 * time.Minute)
	if err := s.remove(t.Context(), f.TenantA, job); !errors.As(err, &snooze) || snooze.Duration != time.Minute || calls != 0 {
		t.Fatalf("running: %v calls=%d", err, calls)
	}
	close(release)
	waitState(t, p, blocking, "completed")
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestLongRequestDrain(t *testing.T) {
	p, f := lifecycleDB(t)
	t.Setenv("REQUEST_TIMEOUT", "10m")
	now := clockStart
	s := service(t, p, WithClock(func() time.Time { return now }))
	calls := 0
	s.AddHook(Hook{Name: "app.cleanup", Run: func(context.Context, int64) error { calls++; return nil }})
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(19 * time.Minute)
	var snooze *river.JobSnoozeError
	if err := s.remove(t.Context(), f.TenantA, job); !errors.As(err, &snooze) || snooze.Duration != time.Minute || calls != 0 {
		t.Fatalf("drain: %v", err)
	}
	now = now.Add(time.Minute)
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

type codedHookError struct{ code string }

func (codedHookError) Error() string  { return "hook-secret-marker" }
func (e codedHookError) Code() string { return e.code }

func TestHookOrderRetryAndSafeErrors(t *testing.T) {
	p, f := lifecycleDB(t)
	var logs bytes.Buffer
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	old := otel.GetMeterProvider()
	otel.SetMeterProvider(mp)
	t.Cleanup(func() { otel.SetMeterProvider(old); _ = mp.Shutdown(context.Background()) })
	now := clockStart
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return now }), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	var order []string
	fail := true
	for _, h := range []struct {
		name  string
		order int
	}{{"app.z", 500}, {"sms.vendor", 410}, {"connect.accounts", 200}, {"billing.customer", 100}, {"sms.numbers", 400}, {"voice.agent", 300}, {"app.a", 500}} {
		s.AddHook(Hook{Name: h.name, Order: h.order, Run: func(context.Context, int64) error {
			order = append(order, h.name)
			if h.name == "connect.accounts" && fail {
				return fmt.Errorf("wrapped: %w", codedHookError{"revoke_failed"})
			}
			return nil
		}})
	}
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	err := s.remove(t.Context(), f.TenantA, job)
	if err == nil || strings.Contains(err.Error(), "hook-secret-marker") || !strings.Contains(err.Error(), "connect.accounts") || !strings.Contains(err.Error(), "revoke_failed") {
		t.Fatalf("safe error: %v", err)
	}
	if !reflect.DeepEqual(order, []string{"billing.customer", "connect.accounts"}) {
		t.Fatal(order)
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='removing'`, f.TenantA) != 1 || number(t, p, `SELECT count(*) FROM memberships WHERE tenant_id=$1`, f.TenantA) != 2 {
		t.Fatal("hook failure deleted rows")
	}
	if strings.Contains(logs.String(), "hook-secret-marker") || strings.Count(logs.String(), `"level":"ERROR"`) != 1 || !strings.Contains(logs.String(), fmt.Sprint(f.TenantA)) {
		t.Fatal(logs.String())
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE changes::text LIKE '%hook-secret-marker%'`) != 0 {
		t.Fatal("event leaked hook text")
	}
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	var count int64
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == "tenants.removal.failures" {
				for _, pt := range m.Data.(metricdata.Sum[int64]).DataPoints {
					count += pt.Value
				}
			}
		}
	}
	if count != 1 {
		t.Fatalf("counter=%d", count)
	}
	fail = false
	order = nil
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	want := []string{"billing.customer", "connect.accounts", "voice.agent", "sms.numbers", "sms.vendor", "app.a", "app.z"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order=%v", order)
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1`, f.TenantA) != 0 {
		t.Fatal("tenant remained")
	}
}

func TestHookAlwaysFailsAndSkip(t *testing.T) {
	p, f := lifecycleDB(t)
	now := clockStart
	var logs bytes.Buffer
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return now }), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	calls := 0
	s.AddHook(Hook{Name: "app.failure", Run: func(context.Context, int64) error { calls++; return codedHookError{"BAD hook-secret-marker"} }})
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	for range 3 {
		if err := s.remove(t.Context(), f.TenantA, job); err == nil || !strings.Contains(err.Error(), "(unknown)") {
			t.Fatalf("error=%v", err)
		}
	}
	if calls != 3 || strings.Count(logs.String(), `"level":"ERROR"`) != 3 || strings.Contains(logs.String(), "hook-secret-marker") {
		t.Fatal(logs.String())
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE action='tenant.hook_failed' AND tenant_id=$1`, f.TenantA) != 3 {
		t.Fatal("failure events")
	}
	if err := s.SkipHook(t.Context(), f.TenantA, "app.failure", "command:test", "Synthetic manual cleanup"); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE action='tenant.hook_skipped' AND tenant_id=$1`, f.TenantA) != 1 {
		t.Fatal("skip event")
	}
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatal("skipped hook ran")
	}
}

func TestDeleteListAndForeignKeyRollback(t *testing.T) {
	p, f := lifecycleDB(t)
	now := clockStart
	sqlExec(t, p, `CREATE TABLE test_duties(id bigint PRIMARY KEY,tenant_id bigint REFERENCES tenants(id))`)
	sqlExec(t, p, `INSERT INTO test_duties VALUES(1,$1)`, f.TenantA)
	s := service(t, p, WithClock(func() time.Time { return now }))
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	err := s.remove(t.Context(), f.TenantA, job)
	want := fmt.Sprintf("tenants: the table test_duties still holds rows of tenant %d\nTry: run the cleanup of that table, then the job tries again", f.TenantA)
	if err == nil || err.Error() != want {
		t.Fatalf("fk error: %v", err)
	}
	if number(t, p, `SELECT count(*) FROM memberships WHERE tenant_id=$1`, f.TenantA) != 2 || number(t, p, `SELECT count(*) FROM tenant_removals`) != 0 {
		t.Fatal("failed transaction deleted data")
	}
	raw, err := os.ReadFile(s.deleteList)
	if err != nil {
		t.Fatal(err)
	}
	var line deletion
	if err := json.Unmarshal(bytes.TrimSpace(raw), &line); err != nil || line.V != 1 || line.TenantID != f.TenantA || !line.RemovedAt.Equal(now) {
		t.Fatalf("list=%s error=%v", raw, err)
	}
	sqlExec(t, p, `DELETE FROM test_duties WHERE tenant_id=$1`, f.TenantA)
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(s.deleteList)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte{'\n'}) != 1 {
		t.Fatalf("duplicate list line: %s", raw)
	}
}

func TestDeleteListRequiredOutsideDev(t *testing.T) {
	p, f := lifecycleDB(t)
	t.Setenv("TENANT_DELETE_LIST", "")
	t.Setenv("SPINUP_ENV", "production")
	now := clockStart
	s := service(t, p, WithClock(func() time.Time { return now }))
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	err := s.remove(t.Context(), f.TenantA, job)
	if err == nil || err.Error() != "tenants: the delete list has no path\nTry: set TENANT_DELETE_LIST, or run spinup upgrade to get the deploy pack that sets it" {
		t.Fatalf("list: %v", err)
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1`, f.TenantA) != 1 {
		t.Fatal("deleted without list")
	}
	var logs bytes.Buffer
	s.env = "dev"
	s.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if err := s.remove(t.Context(), f.TenantA, job); err != nil {
		t.Fatal(err)
	}
	if strings.Count(logs.String(), `"level":"WARN"`) != 1 {
		t.Fatal(logs.String())
	}
}

func auditFile(t *testing.T, s *Service, id int64) ([]audit.Event, string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(s.deleteList), "audit", fmt.Sprintf("tenant-%d.jsonl.gz", id))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	dec := json.NewDecoder(gz)
	var events []audit.Event
	for {
		var e audit.Event
		err := dec.Decode(&e)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	for i, e := range events {
		if e.TenantID != id || (i > 0 && events[i-1].ID >= e.ID) {
			t.Fatal("audit file order or scope")
		}
	}
	return events, digest
}

func TestAuditFilePruneAndRecovery(t *testing.T) {
	p, f := lifecycleDB(t)
	now := clockStart
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return now }))
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	sqlExec(t, p, `CREATE FUNCTION fail_removed() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='tenant.removed' THEN RAISE EXCEPTION 'synthetic failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_removed BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION fail_removed()`)
	if err := s.remove(t.Context(), f.TenantA, job); err == nil {
		t.Fatal("step 7 did not fail")
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1`, f.TenantA) != 0 || number(t, p, `SELECT count(*) FROM tenant_removals WHERE tenant_id=$1`, f.TenantA) != 1 {
		t.Fatal("journal missing")
	}
	events, _ := auditFile(t, s, f.TenantA)
	if len(events) == 0 {
		t.Fatal("empty audit file")
	}
	sqlExec(t, p, `UPDATE river_job SET state='discarded',finalized_at=now() WHERE id=$1`, job)
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	replacement := number(t, p, `SELECT id FROM river_job WHERE kind='tenants.remove' AND state='available'`)
	if replacement == job {
		t.Fatal("journal did not make new job")
	}
	sqlExec(t, p, `DROP TRIGGER fail_removed ON audit_events`)
	if err := s.remove(t.Context(), f.TenantA, replacement); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_removals WHERE tenant_id=$1`, f.TenantA) != 0 || number(t, p, `SELECT count(*) FROM audit_events WHERE tenant_id=$1`, f.TenantA) != 0 {
		t.Fatal("prune did not finish")
	}
	final, digest := auditFile(t, s, f.TenantA)
	if len(final) < len(events) {
		t.Fatal("retry lost exported events")
	}
	rows, err := audit.List(t.Context(), p, audit.Filter{Action: "tenant.removed", RecordID: fmt.Sprint(f.TenantA)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("removed event: %v %v", rows, err)
	}
	if rows[0].TenantID != 0 || !strings.Contains(string(rows[0].Changes), digest) || !strings.Contains(string(rows[0].Changes), fmt.Sprint(len(final))) {
		t.Fatalf("receipt: %+v", rows[0])
	}
	if err := s.remove(t.Context(), f.TenantA, replacement); err != nil {
		t.Fatal(err)
	}
}

func waitState(t *testing.T, p *pgxpool.Pool, id int64, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var state string
		if err := p.QueryRow(ctx, `SELECT state FROM river_job WHERE id=$1`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("state=%s want=%s", state, want)
		case <-tick.C:
		}
	}
}

func TestWorkPersistsOnlySafeHookError(t *testing.T) {
	p, f := lifecycleDB(t)
	now := clockStart
	var logs bytes.Buffer
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return now }), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	var calls atomic.Int32
	s.AddHook(Hook{Name: "app.failure", Run: func(context.Context, int64) error { calls.Add(1); return codedHookError{"safe_code"} }})
	job := dueTenant(t, s, f.TenantA)
	now = now.Add(5 * time.Minute)
	sqlExec(t, p, `UPDATE river_job SET max_attempts=1 WHERE id=$1`, job)
	w, err := jobs.NewWorker(p, jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(s.logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Work(w)
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
	waitState(t, p, job, "discarded")
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Stop(stopCtx); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := p.QueryRow(t.Context(), `SELECT errors::text FROM river_job WHERE id=$1`, job).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || !strings.Contains(raw, "safe_code") || !strings.Contains(raw, "app.failure") || !strings.Contains(raw, fmt.Sprint(f.TenantA)) || strings.Contains(raw, "hook-secret-marker") || strings.Contains(logs.String(), "hook-secret-marker") {
		t.Fatalf("stored=%s log=%s", raw, logs.String())
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='removing'`, f.TenantA) != 1 {
		t.Fatal("failed tenant state")
	}
}

func TestHookRegistrationChecks(t *testing.T) {
	p, _ := lifecycleDB(t)
	for _, name := range []string{"Bad", "", strings.Repeat("x", 65)} {
		t.Run("name_"+name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid name accepted")
				}
			}()
			service(t, p).AddHook(Hook{Name: name, Run: func(context.Context, int64) error { return nil }})
		})
	}
	for _, kind := range []string{"nil", "duplicate", "after_work"} {
		t.Run(kind, func(t *testing.T) {
			s := service(t, p)
			h := Hook{Name: "app.cleanup", Run: func(context.Context, int64) error { return nil }}
			switch kind {
			case "nil":
				h.Run = nil
			case "duplicate":
				s.AddHook(h)
			case "after_work":
				w, err := jobs.NewWorker(p)
				if err != nil {
					t.Fatal(err)
				}
				s.Work(w)
			}
			defer func() {
				if recover() == nil {
					t.Fatal("invalid hook accepted")
				}
			}()
			s.AddHook(h)
		})
	}
}

func TestAuditDiscardedJobCompletesWithReplacement(t *testing.T) {
	p, f := lifecycleDB(t)
	var ticks atomic.Int64
	ticks.Store(clockStart.UnixNano())
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return time.Unix(0, ticks.Load()) }), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	job := dueTenant(t, s, f.TenantA)
	ticks.Add(int64(5 * time.Minute))
	sqlExec(t, p, `CREATE FUNCTION refuse_finish() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='tenant.removed' THEN RAISE EXCEPTION 'synthetic failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER refuse_finish BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION refuse_finish()`)
	sqlExec(t, p, `UPDATE river_job SET max_attempts=1 WHERE id=$1`, job)
	w, err := jobs.NewWorker(p, jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(s.logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Work(w)
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
	waitState(t, p, job, "discarded")
	if number(t, p, `SELECT count(*) FROM tenant_removals WHERE tenant_id=$1`, f.TenantA) != 1 {
		t.Fatal("discard lost the removal record")
	}
	sqlExec(t, p, `DROP TRIGGER refuse_finish ON audit_events`)
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	replacement := number(t, p, `SELECT max(id) FROM river_job WHERE kind='tenants.remove' AND args->>'tenant_id'=$1`, fmt.Sprint(f.TenantA))
	if replacement == job {
		t.Fatal("missing replacement")
	}
	waitState(t, p, replacement, "completed")
	if number(t, p, `SELECT count(*) FROM tenant_removals WHERE tenant_id=$1`, f.TenantA) != 0 {
		t.Fatal("replacement kept the removal record")
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE action='tenant.removed' AND record_id=$1`, fmt.Sprint(f.TenantA)) != 1 {
		t.Fatal("receipt missing")
	}
}
