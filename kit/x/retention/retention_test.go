package retention

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

var instant = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	return testkit.DB(t)
}

func execSQL(t *testing.T, p *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := p.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func scalar(t *testing.T, p *pgxpool.Pool, sql string) int64 {
	t.Helper()
	var n int64
	if err := p.QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func registry(p *pgxpool.Pool, opts ...Option) *Registry {
	base := []Option{WithClock(func() time.Time { return instant }), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}
	return New(p, append(base, opts...)...)
}

func rule(name string) Rule {
	return Rule{Name: name, Table: "samples", TimeColumn: "created_at", Period: 24 * time.Hour, Action: Delete}
}

func run(t *testing.T, r *Registry) map[string]int64 {
	t.Helper()
	n, err := r.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func panicOf(fn func()) (s string) {
	defer func() { s = fmt.Sprint(recover()) }()
	fn()
	return ""
}

func TestAddPanics(t *testing.T) {
	fn := func(context.Context, time.Time, int) (int, error) { return 0, nil }
	tests := []struct {
		name string
		edit func(*Rule)
	}{
		{"empty name", func(v *Rule) { v.Name = "" }},
		{"uppercase", func(v *Rule) { v.Name = "Sample" }},
		{"long name", func(v *Rule) { v.Name = strings.Repeat("a", 65) }},
		{"dash", func(v *Rule) { v.Name = "a-b" }},
		{"short period", func(v *Rule) { v.Period = time.Minute }},
		{"both forms", func(v *Rule) { v.Func = fn }},
		{"neither form", func(v *Rule) { v.Table, v.TimeColumn, v.Action = "", "", 0 }},
		{"missing table", func(v *Rule) { v.Table = "" }},
		{"missing time", func(v *Rule) { v.TimeColumn = "" }},
		{"bad action", func(v *Rule) { v.Action = 99 }},
		{"clear columns", func(v *Rule) { v.Action = Clear }},
		{"marker", func(v *Rule) { v.Action = MarkTenants }},
		{"func with columns", func(v *Rule) { *v = Rule{Name: v.Name, Period: time.Hour, Func: fn, Columns: []string{"value"}} }},
		{"func with where", func(v *Rule) { *v = Rule{Name: v.Name, Period: time.Hour, Func: fn, Where: "true"} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := rule("sample")
			tc.edit(&v)
			text := panicOf(func() { registry(nil).Add(v) })
			if !strings.Contains(text, fmt.Sprintf("%q", v.Name)) || !strings.Contains(text, "\nTry: ") {
				t.Fatalf("panic = %q", text)
			}
		})
	}
	r := registry(nil)
	r.Add(rule("sample"))
	if s := panicOf(func() { r.Add(rule("sample")) }); !strings.Contains(s, "sample") || !strings.Contains(s, "\nTry: ") {
		t.Fatal(s)
	}
}

func TestCatalog(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE samples (id bigint, created_at text, value text)`)
	execSQL(t, p, `CREATE TABLE samples_ok (id bigint, created_at timestamptz, value text)`)
	r := registry(p)
	a, b, c, d := rule("missing_table"), rule("missing_column"), rule("wrong_type"), rule("clear_column")
	a.Table, b.TimeColumn, d.Table, d.Action, d.Columns = "absent", "absent", "samples_ok", Clear, []string{"missing_clear"}
	r.Add(a, b, c, d)
	err := r.Check(t.Context())
	for _, want := range []string{a.Name, b.Name, c.Name, d.Name, "missing_clear", "Try:"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %s: %v", want, err)
		}
	}
	for _, action := range []Action{Delete, MarkTenants} {
		v := rule("no_tenant")
		v.Action = action
		if action == Delete {
			v.TenantPeriod = func(context.Context, Querier) (map[int64]time.Duration, error) { return nil, nil }
		}
		r := registry(p, WithMarker(func(context.Context, int64, string) error { return nil }))
		if s := panicOf(func() { r.Add(v) }); !strings.Contains(s, v.Name) || !strings.Contains(s, "tenant_id") || !strings.Contains(s, "\nTry: ") {
			t.Fatalf("panic = %q", s)
		}
	}
}

func TestDeleteClearAndUTCDate(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE samples (id bigint, created_at timestamptz, day date, value text, keep boolean);
		INSERT INTO samples VALUES
		(1, '2026-10-19 11:59:59Z', '2026-10-18', 'a', false),
		(2, '2026-10-19 12:00:00Z', '2026-10-19', 'b', false),
		(3, '2026-10-18 12:00:00Z', '2026-10-20', 'c', true)`)
	r := registry(p)
	v := rule("clear")
	v.Action, v.Columns, v.Where = Clear, []string{"value"}, "NOT keep"
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 1 || scalar(t, p, `SELECT count(*) FROM samples WHERE value IS NULL`) != 1 {
		t.Fatal(n)
	}
	if n := run(t, r)[v.Name]; n != 0 {
		t.Fatal(n)
	}
	r = registry(p)
	v = rule("delete")
	v.Where = "NOT keep"
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 1 || scalar(t, p, `SELECT count(*) FROM samples`) != 2 {
		t.Fatal(n)
	}
	// This cut is October 20 locally, but October 19 in UTC.
	r = registry(p, WithClock(func() time.Time { return time.Date(2026, 10, 21, 0, 30, 0, 0, time.FixedZone("test", 2*3600)) }))
	v = rule("date")
	v.TimeColumn = "day"
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 0 {
		t.Fatal(n)
	}
	execSQL(t, p, `INSERT INTO samples VALUES (4,'2026-10-20Z','2026-10-18','d',false)`)
	if n := run(t, r)[v.Name]; n != 1 {
		t.Fatal(n)
	}
	if err := r.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMarkTenants(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE tenants (id bigint PRIMARY KEY, state text);
		INSERT INTO tenants VALUES (1,'active'), (2,'marked'), (3,'active'), (4,'active');
		CREATE TABLE samples (tenant_id bigint, created_at timestamptz, keep boolean);
		INSERT INTO samples VALUES (1,'2026-10-18Z',false), (1,'2026-10-18Z',false),
		(2,'2026-10-18Z',false), (3,'2026-10-20Z',false), (4,'2026-10-18Z',true)`)
	var marked []int64
	r := registry(p, WithMarker(func(ctx context.Context, id int64, reason string) error {
		if reason != "retention:mark" {
			t.Fatal(reason)
		}
		marked = append(marked, id)
		_, err := p.Exec(ctx, `UPDATE tenants SET state = 'marked' WHERE id = $1`, id)
		return err
	}))
	v := rule("mark")
	v.Action, v.Where = MarkTenants, "NOT keep"
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 1 || !reflect.DeepEqual(marked, []int64{1}) {
		t.Fatal(n, marked)
	}
	if n := run(t, r)[v.Name]; n != 0 {
		t.Fatal(n)
	}
}

func TestBatchesAndBudget(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE samples (id bigint, created_at timestamptz);
		INSERT INTO samples SELECT i, '2026-10-18Z' FROM generate_series(1,250) AS i;
		CREATE TABLE batches (tx bigint PRIMARY KEY);
		CREATE FUNCTION track_batch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO batches VALUES (txid_current()) ON CONFLICT DO NOTHING; RETURN OLD; END $$;
		CREATE TRIGGER track AFTER DELETE ON samples FOR EACH ROW EXECUTE FUNCTION track_batch()`)
	r := registry(p, WithBatch(100))
	r.Add(rule("delete"))
	if n := run(t, r)["delete"]; n != 250 || scalar(t, p, `SELECT count(*) FROM batches`) != 3 {
		t.Fatal(n)
	}
	clock, remaining, calls := instant, 250, 0
	r = registry(p, WithBatch(100), WithBudget(time.Second), WithClock(func() time.Time { return clock }))
	r.Add(Rule{Name: "files", Period: time.Hour, Func: func(_ context.Context, cut time.Time, limit int) (int, error) {
		if !cut.Equal(clock.Add(-time.Hour)) {
			t.Fatal(cut)
		}
		calls++
		n := min(remaining, limit)
		remaining -= n
		clock = clock.Add(time.Second)
		return n, nil
	}})
	if n := run(t, r)["files"]; n != 100 || remaining != 150 || calls != 1 {
		t.Fatal(n, remaining, calls)
	}
	if n := run(t, r)["files"]; n != 100 || remaining != 50 {
		t.Fatal(n, remaining)
	}
	if n := run(t, r)["files"]; n != 50 || remaining != 0 {
		t.Fatal(n, remaining)
	}
}

func meter(t *testing.T) *metric.ManualReader {
	t.Helper()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	old := otel.GetMeterProvider()
	otel.SetMeterProvider(mp)
	t.Cleanup(func() { otel.SetMeterProvider(old); _ = mp.Shutdown(context.Background()) })
	return reader
}

func counter(t *testing.T, reader *metric.ManualReader, name string, attrs map[string]string) int64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || !sum.IsMonotonic {
				t.Fatalf("counter = %+v", m)
			}
			for _, point := range sum.DataPoints {
				got := map[string]string{}
				for _, a := range point.Attributes.ToSlice() {
					got[string(a.Key)] = a.Value.AsString()
				}
				if reflect.DeepEqual(attrs, got) {
					return point.Value
				}
			}
		}
	}
	t.Fatalf("missing %s %v", name, attrs)
	return 0
}

func TestLocksAndMetrics(t *testing.T) {
	p := database(t)
	reader := meter(t)
	other, err := pgxpool.New(t.Context(), p.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	v := Rule{Name: "locked", Period: time.Hour, Func: func(ctx context.Context, _ time.Time, _ int) (int, error) {
		close(started)
		select {
		case <-release:
			return 1, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}}
	a, b := registry(p), registry(other)
	a.Add(v)
	b.Add(v)
	finished := make(chan error, 1)
	go func() { _, err := a.Run(t.Context()); finished <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not start")
	}
	if n := run(t, b)[v.Name]; n != 0 {
		t.Fatal(n)
	}
	if n := counter(t, reader, "retention.runs", map[string]string{"rule": v.Name, "result": "skipped"}); n != 1 {
		t.Fatal(n)
	}
	once.Do(func() { close(release) })
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if n := counter(t, reader, "retention.rows", map[string]string{"rule": v.Name, "action": "func"}); n != 1 {
		t.Fatal(n)
	}
	if n := counter(t, reader, "retention.runs", map[string]string{"rule": v.Name, "result": "ok"}); n != 1 {
		t.Fatal(n)
	}
}

func TestLockedRowAndTenantPeriods(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE samples (id bigint, tenant_id bigint, created_at timestamptz);
		INSERT INTO samples VALUES (1,1,'2026-10-18Z'), (2,2,'2026-10-18Z'), (3,3,'2026-10-18Z'),
		(4,4,'2026-10-20 06:00Z'), (5,4,'2026-10-20 11:30Z')`)
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT * FROM samples WHERE id = 1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r := registry(p)
	v := rule("periods")
	v.TenantPeriod = func(context.Context, Querier) (map[int64]time.Duration, error) {
		calls++
		return map[int64]time.Duration{2: 72 * time.Hour, 4: time.Hour}, nil
	}
	r.Add(v)
	if n := run(t, r)[v.Name]; n != 2 || calls != 1 {
		t.Fatal(n, calls)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := run(t, r)[v.Name]; n != 1 || scalar(t, p, `SELECT count(*) FROM samples WHERE tenant_id = 2`) != 1 {
		t.Fatal(n)
	}
	if n := scalar(t, p, `SELECT count(*) FROM samples WHERE tenant_id = 4`); n != 1 {
		t.Fatal(n)
	}
}

func TestRuleErrorsAndPartialMetric(t *testing.T) {
	p := database(t)
	reader := meter(t)
	execSQL(t, p, `CREATE TABLE samples (tenant_id bigint, created_at timestamptz); INSERT INTO samples VALUES (1,'2026-10-18Z')`)
	var logs bytes.Buffer
	clock := instant
	r := registry(p, WithBudget(time.Second), WithClock(func() time.Time { return clock }), WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for i, period := range []time.Duration{time.Minute, 3651 * 24 * time.Hour} {
		v := rule(fmt.Sprintf("bad%d", i))
		v.TenantPeriod = func(context.Context, Querier) (map[int64]time.Duration, error) {
			return map[int64]time.Duration{1: period}, nil
		}
		r.Add(v)
	}
	r.Add(Rule{Name: "error", Period: time.Hour, Func: func(context.Context, time.Time, int) (int, error) { return 0, errors.New("test failure") }})
	r.Add(rule("good"))
	r.Add(Rule{Name: "partial", Period: time.Hour, Func: func(_ context.Context, _ time.Time, limit int) (int, error) {
		clock = clock.Add(time.Second)
		return limit, nil
	}})
	counts, err := r.Run(t.Context())
	if err == nil || counts["good"] != 1 || !strings.Contains(err.Error(), "Try:") {
		t.Fatal(counts, err)
	}
	for _, name := range []string{"bad0", "bad1", "error"} {
		if !strings.Contains(err.Error(), name) || !strings.Contains(logs.String(), "rule="+name) {
			t.Fatal(err, logs.String())
		}
		if n := counter(t, reader, "retention.runs", map[string]string{"rule": name, "result": "error"}); n != 1 {
			t.Fatal(n)
		}
	}
	if n := counter(t, reader, "retention.runs", map[string]string{"rule": "partial", "result": "partial"}); n != 1 {
		t.Fatal(n)
	}
	if strings.Count(logs.String(), "level=ERROR") != 3 {
		t.Fatal(logs.String())
	}
}

func TestAuditDelete(t *testing.T) {
	p := database(t)
	fsys := packsql.Kit(t, "auth", "audit")
	m, err := db.NewMigrator(p.Config().ConnString(), fsys, db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	execSQL(t, p, `CREATE TABLE samples (id bigint PRIMARY KEY, tenant_id bigint, created_at timestamptz, value text);
		INSERT INTO samples VALUES (1,101,'2026-10-18Z','synthetic');
		CREATE TRIGGER samples_audit AFTER DELETE ON samples FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id')`)
	r := registry(p)
	r.Add(rule("audit"))
	if n := run(t, r)["audit"]; n != 1 {
		t.Fatal(n)
	}
	if n := scalar(t, p, `SELECT count(*) FROM audit_events WHERE action = 'delete' AND table_name = 'samples'
		AND tenant_id = 101 AND changes = '{}'::jsonb AND actor_kind = 'system' AND source = 'job' AND reason = 'retention:audit'`); n != 1 {
		t.Fatal(n)
	}
	var setting string
	if err := p.QueryRow(t.Context(), `SELECT coalesce(current_setting('spinup.audit_values', true), '')`).Scan(&setting); err != nil || setting == "off" {
		t.Fatal(setting, err)
	}
}

func TestCommandAndSchedule(t *testing.T) {
	p := database(t)
	execSQL(t, p, `CREATE TABLE samples (tenant_id bigint, created_at timestamptz);
		CREATE TABLE uncovered (tenant_id bigint); CREATE TABLE plain (id bigint)`)
	r := registry(p)
	r.Add(rule("sample"))
	var out bytes.Buffer
	if err := r.command(t.Context(), []string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sample", "samples", "Tables with tenant data and no retention rule", "uncovered"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
	if strings.Contains(out.String(), "plain") {
		t.Fatal(out.String())
	}
	for _, args := range [][]string{nil, {"wrong"}, {"run", "extra"}, {"list", "extra"}} {
		if err := r.Command()(t.Context(), args); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatal(args, err)
		}
	}
	if err := r.command(t.Context(), []string{"run"}, &out); err != nil || !strings.Contains(out.String(), "sample") {
		t.Fatal(out.String(), err)
	}
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), p.Config().ConnString()); err != nil {
		t.Fatal(err)
	}
	w, err := jobs.NewWorker(p, jobs.WithClock(func() time.Time { return instant }))
	if err != nil {
		t.Fatal(err)
	}
	r.Schedule(w, jobs.Daily(3, 30))
	if !reflect.DeepEqual(w.Kinds(), []string{"retention.run"}) {
		t.Fatal(w.Kinds())
	}
	if s := panicOf(func() { r.Add(rule("late")) }); !strings.Contains(s, "late") || !strings.Contains(s, "\nTry: ") {
		t.Fatal(s)
	}
	for _, want := range []int{1, 0} {
		if n, err := w.InsertDue(t.Context()); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	if n := scalar(t, p, `SELECT count(*) FROM river_job WHERE kind = 'retention.run' AND args->>'at' = '2026-10-20T03:30:00Z'`); n != 1 {
		t.Fatal(n)
	}
}
