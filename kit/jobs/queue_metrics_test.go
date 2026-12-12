package jobs_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/telemetry"
)

type queueQueryTrace struct {
	mu  sync.Mutex
	sql []string
}

func (q *queueQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.sql = append(q.sql, d.SQL)
	return ctx
}

func (*queueQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *queueQueryTrace) statements() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.sql...)
}

func queueMetricPool(t *testing.T) (*pgxpool.Pool, *queueQueryTrace) {
	t.Helper()
	base := migrated(t)
	cfg := base.Config()
	trace := &queueQueryTrace{}
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, trace
}

func queueMeter(t *testing.T, enabled bool) *sdkmetric.ManualReader {
	t.Helper()
	if enabled {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/x-protobuf")
		}))
		t.Cleanup(server.Close)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
		t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
		stop, err := telemetry.Setup(t.Context(), telemetry.Options{ServiceName: "test-worker"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := stop(ctx); err != nil {
				t.Error(err)
			}
		})
	} else if telemetry.Enabled() {
		t.Fatal("telemetry must be off")
	}
	previous := otel.GetMeterProvider()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetMeterProvider(previous)
	})
	return reader
}

// queuePoints returns all queue instruments, with each point keyed by its labels.
func queuePoints(t *testing.T, reader *sdkmetric.ManualReader) map[string]map[string]float64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	result := map[string]map[string]float64{}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if !strings.HasPrefix(m.Name, "jobs.queue.") {
				continue
			}
			points := map[string]float64{}
			result[m.Name] = points
			switch d := m.Data.(type) {
			case metricdata.Gauge[int64]:
				if m.Unit != "{job}" {
					t.Errorf("%s unit = %q", m.Name, m.Unit)
				}
				for _, p := range d.DataPoints {
					queue, _ := p.Attributes.Value("queue")
					state, _ := p.Attributes.Value("state")
					points[queue.AsString()+"/"+state.AsString()] = float64(p.Value)
				}
			case metricdata.Gauge[float64]:
				if m.Unit != "s" {
					t.Errorf("%s unit = %q", m.Name, m.Unit)
				}
				for _, p := range d.DataPoints {
					queue, _ := p.Attributes.Value("queue")
					points[queue.AsString()+"/"] = p.Value
				}
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					points["total"] += float64(p.Value)
				}
			default:
				t.Fatalf("%s has unexpected data %T", m.Name, d)
			}
		}
	}
	return result
}

func putQueueRow(t *testing.T, pool *pgxpool.Pool, queue, state string, at, finalized time.Time) {
	t.Helper()
	var end any
	if !finalized.IsZero() {
		end = finalized
	}
	_, err := pool.Exec(t.Context(), `INSERT INTO river_job
 (kind, args, queue, state, scheduled_at, finalized_at, max_attempts, priority)
 VALUES ('test_queue', '{}', $1, $2, $3, $4, 25, 1)`, queue, state, at, end)
	if err != nil {
		t.Fatal(err)
	}
}

func TestQueueMetricsValues(t *testing.T) {
	pool, _ := queueMetricPool(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	states := []string{"available", "scheduled", "retryable", "running", "pending"}
	for i, queue := range []string{"default", "secondary"} {
		at := now.Add(-90500 * time.Millisecond)
		if i == 1 {
			at = now.Add(time.Hour)
		}
		for j, state := range states {
			for range i + j + 1 {
				putQueueRow(t, pool, queue, state, at, time.Time{})
			}
		}
		for range i + 1 {
			putQueueRow(t, pool, queue, "discarded", at, now.Add(-time.Hour))
		}
		// The 24-hour boundary and finished states do not count.
		putQueueRow(t, pool, queue, "discarded", at, now.Add(-24*time.Hour))
		putQueueRow(t, pool, queue, "discarded", at, now.Add(-25*time.Hour))
		putQueueRow(t, pool, queue, "completed", at, now)
		putQueueRow(t, pool, queue, "cancelled", at, now)
	}
	reader := queueMeter(t, true)
	w, err := jobs.NewWorker(pool, quiet(), jobs.WithClock(func() time.Time { return now }),
		jobs.WithQueue("secondary", 1), jobs.WithQueue("empty", 1))
	if err != nil {
		t.Fatal(err)
	}
	// The API client must not register the gauges.
	if _, err := jobs.New(pool, quiet()); err != nil {
		t.Fatal(err)
	}
	if got := queuePoints(t, reader); len(got) != 0 {
		t.Fatalf("before Start: %v", got)
	}
	startWorker(t, w)
	got := queuePoints(t, reader)
	for i, queue := range []string{"default", "secondary", "empty"} {
		for j, state := range states {
			want := float64(i + j + 1)
			if queue == "empty" {
				want = 0
			}
			if v := got["jobs.queue.jobs"][queue+"/"+state]; v != want {
				t.Errorf("%s/%s = %v, want %v", queue, state, v, want)
			}
		}
		wantAge := 0.0
		if queue == "default" {
			wantAge = 90.5
		}
		if v := got["jobs.queue.oldest_age"][queue+"/"]; v != wantAge {
			t.Errorf("%s age = %v, want %v", queue, v, wantAge)
		}
		wantFailed := float64(i + 1)
		if queue == "empty" {
			wantFailed = 0
		}
		if v := got["jobs.queue.failed"][queue+"/"]; v != wantFailed {
			t.Errorf("%s failed = %v, want %v", queue, v, wantFailed)
		}
	}
	if len(got["jobs.queue.jobs"]) != 15 || len(got["jobs.queue.oldest_age"]) != 3 || len(got["jobs.queue.failed"]) != 3 {
		t.Fatalf("missing zero values: %v", got)
	}
	if err := w.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := queuePoints(t, reader); len(after["jobs.queue.jobs"])+len(after["jobs.queue.oldest_age"])+len(after["jobs.queue.failed"]) != 0 {
		t.Fatalf("gauges remain after Stop: %v", after)
	}
}

func TestQueueMetricsCacheAndReadOnly(t *testing.T) {
	pool, trace := queueMetricPool(t)
	reader := queueMeter(t, true)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	w, err := jobs.NewWorker(pool, quiet(), jobs.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	startWorker(t, w)
	check := func(reads int) {
		t.Helper()
		got := queuePoints(t, reader)
		if _, ok := got["jobs.queue.oldest_age"]["default/"]; !ok {
			t.Fatal("the empty default queue has no sample")
		}
		sql := strings.Join(trace.statements(), "\n")
		if n := strings.Count(sql, "FROM river_job"); n != 3*reads {
			t.Fatalf("queue queries = %d, want %d: %s", n, 3*reads, sql)
		}
		if strings.Count(sql, "SET TRANSACTION READ ONLY") != reads || strings.Count(sql, "SET LOCAL statement_timeout = '5s'") != reads {
			t.Fatalf("missing transaction limits: %s", sql)
		}
	}
	check(1)
	now = now.Add(29 * time.Second)
	check(1)
	now = now.Add(2 * time.Second)
	check(2)
}

func TestQueueMetricsReadFailure(t *testing.T) {
	pool, _ := queueMetricPool(t)
	reader := queueMeter(t, true)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var logs bytes.Buffer
	w, err := jobs.NewWorker(pool, jobs.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		jobs.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	startWorker(t, w)
	if got := queuePoints(t, reader); len(got["jobs.queue.oldest_age"]) != 1 {
		t.Fatal("the first read must succeed")
	}
	if _, err := pool.Exec(t.Context(), "ALTER TABLE river_job RENAME TO private_queue_value"); err != nil {
		t.Fatal(err)
	}
	for i, advance := range []time.Duration{31 * time.Second, 31 * time.Second, 10 * time.Minute} {
		now = now.Add(advance)
		got := queuePoints(t, reader)
		for _, name := range []string{"jobs.queue.jobs", "jobs.queue.oldest_age", "jobs.queue.failed"} {
			if len(got[name]) != 0 {
				t.Errorf("failed read returned %s: %v", name, got[name])
			}
		}
		if n := got["jobs.queue.read_errors"]["total"]; n != float64(i+1) {
			t.Errorf("read errors = %v, want %d", n, i+1)
		}
		warns := 1
		if i == 2 {
			warns = 2
		}
		if n := strings.Count(logs.String(), `"level":"WARN"`); n != warns+1 { // Start also warns about no registered job.
			t.Errorf("warnings = %d, want %d: %s", n, warns+1, logs.String())
		}
	}
	if strings.Contains(logs.String(), "river_job") || strings.Contains(logs.String(), "private_queue_value") || !strings.Contains(logs.String(), "42P01") {
		t.Fatalf("the log must contain only the error class: %s", logs.String())
	}
}

func TestQueueMetricsDisabled(t *testing.T) {
	pool, trace := queueMetricPool(t)
	reader := queueMeter(t, false)
	w, err := jobs.NewWorker(pool, quiet())
	if err != nil {
		t.Fatal(err)
	}
	startWorker(t, w)
	if got := queuePoints(t, reader); len(got) != 0 {
		t.Fatalf("telemetry is off: %v", got)
	}
	if sql := trace.statements(); len(sql) != 0 {
		t.Fatalf("telemetry is off but SQL ran: %v", sql)
	}
}
