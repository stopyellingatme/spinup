package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/telemetry"
)

var queueStates = [...]string{"available", "scheduled", "retryable", "running", "pending"}

type queueSample struct {
	jobs   map[string]int64
	age    float64
	failed int64
}

// queueMetrics shares one bounded read across all gauges and concurrent readers.
// A failed refresh clears the samples until the next refresh.
type queueMetrics struct {
	mu       sync.Mutex
	readAt   time.Time
	samples  map[string]*queueSample
	warnAt   time.Time
	warned   bool
	readOnce bool
}

func (w *Worker) observeQueues() (metric.Registration, error) {
	if !telemetry.Enabled() {
		return nil, nil
	}
	meter := telemetry.Meter("github.com/stopyellingatme/spinup/kit/jobs")
	count, errCount := meter.Int64ObservableGauge("jobs.queue.jobs", metric.WithUnit("{job}"))
	age, errAge := meter.Float64ObservableGauge("jobs.queue.oldest_age", metric.WithUnit("s"))
	failed, errFailed := meter.Int64ObservableGauge("jobs.queue.failed", metric.WithUnit("{job}"))
	readErrors, errErrors := meter.Int64Counter("jobs.queue.read_errors")
	if err := errors.Join(errCount, errAge, errFailed, errErrors); err != nil {
		return nil, err
	}
	cache := &queueMetrics{}
	return meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		now := w.now()
		if !cache.readOnce || now.Sub(cache.readAt) >= 30*time.Second {
			cache.readAt, cache.readOnce = now, true
			var err error
			cache.samples, err = readQueueMetrics(ctx, w.pool, w.cfg.queues, now)
			if err != nil {
				readErrors.Add(ctx, 1)
				cache.warn(ctx, w.cfg.logger, now, err)
			}
		}
		for queue, sample := range cache.samples {
			attrs := metric.WithAttributes(attribute.String("queue", queue))
			for _, state := range queueStates {
				observer.ObserveInt64(count, sample.jobs[state], metric.WithAttributes(
					attribute.String("queue", queue), attribute.String("state", state)))
			}
			observer.ObserveFloat64(age, sample.age, attrs)
			observer.ObserveInt64(failed, sample.failed, attrs)
		}
		return nil
	}, count, age, failed)
}

func (c *queueMetrics) warn(ctx context.Context, logger *slog.Logger, now time.Time, err error) {
	if c.warned && now.Sub(c.warnAt) < 10*time.Minute {
		return
	}
	c.warnAt, c.warned = now, true
	class := fmt.Sprintf("%T", err)
	var coded interface{ SQLState() string }
	if errors.As(err, &coded) {
		class = coded.SQLState()
	}
	logger.WarnContext(ctx, "jobs: queue metrics read failed\nTry: check PostgreSQL and the worker database permissions", "error_class", class)
}

func readQueueMetrics(ctx context.Context, pool *pgxpool.Pool, queues map[string]int, now time.Time) (map[string]*queueSample, error) {
	// Bound pool acquisition and the whole transaction as well as each statement.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET TRANSACTION READ ONLY"); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
		return nil, err
	}
	samples := map[string]*queueSample{}
	get := func(queue string) *queueSample {
		if samples[queue] == nil {
			samples[queue] = &queueSample{jobs: map[string]int64{}}
		}
		return samples[queue]
	}
	get(DefaultQueue)
	for queue := range queues {
		get(queue)
	}
	rows, err := tx.Query(ctx, `SELECT queue, state, count(*) FROM river_job
 WHERE state IN ('available', 'scheduled', 'retryable', 'running', 'pending')
 GROUP BY queue, state`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var queue, state string
		var count int64
		if err := rows.Scan(&queue, &state, &count); err != nil {
			rows.Close()
			return nil, err
		}
		get(queue).jobs[state] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT queue, extract(epoch FROM $1::timestamptz - min(scheduled_at)) FROM river_job
 WHERE state = 'available' AND scheduled_at <= $1
 GROUP BY queue`, now)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var queue string
		var age float64
		if err := rows.Scan(&queue, &age); err != nil {
			rows.Close()
			return nil, err
		}
		get(queue).age = age
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT queue, count(*) FROM river_job
 WHERE state = 'discarded' AND finalized_at > $1::timestamptz - interval '24 hours'
 GROUP BY queue`, now)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var queue string
		var count int64
		if err := rows.Scan(&queue, &count); err != nil {
			rows.Close()
			return nil, err
		}
		get(queue).failed = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return samples, nil
}
