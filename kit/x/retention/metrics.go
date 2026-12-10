package retention

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/telemetry"
)

type counters struct {
	rows metric.Int64Counter
	runs metric.Int64Counter
}

func newCounters() (counters, error) {
	m := telemetry.Meter("github.com/stopyellingatme/spinup/kit/x/retention")
	rows, e1 := m.Int64Counter("retention.rows", metric.WithUnit("{row}"))
	runs, e2 := m.Int64Counter("retention.runs", metric.WithUnit("{run}"))
	return counters{rows: rows, runs: runs}, errors.Join(e1, e2)
}

func (c counters) record(ctx context.Context, v Rule, n int64, result string) {
	c.rows.Add(ctx, n, metric.WithAttributes(attribute.String("rule", v.Name), attribute.String("action", v.Action.String())))
	c.runs.Add(ctx, 1, metric.WithAttributes(attribute.String("rule", v.Name), attribute.String("result", result)))
}
