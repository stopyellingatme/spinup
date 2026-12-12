package webhooks

import (
	"context"
	"io"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// The kinds of the two jobs.
const (
	KindProcess = kindProcess
	KindPrune   = kindPrune
)

// Process runs one try of the job webhooks_process.
func (m *Module) Process(ctx context.Context, id int64, attempt int) error {
	return m.process(ctx, id, attempt)
}

// Upkeep runs the job webhooks_prune one time.
func (m *Module) Upkeep(ctx context.Context) error { return m.upkeep(ctx) }

// WorkWith registers the jobs as Work does, with periodic in place of PeriodicOnStart.
func (m *Module) WorkWith(w *jobs.Worker, periodic func(time.Duration, jobs.Args)) {
	m.work(w, periodic)
}

// RunCommand runs the app command with out as the standard output.
func (m *Module) RunCommand(ctx context.Context, args []string, out io.Writer) error {
	return m.runCommand(ctx, args, out)
}

// WithAfterRollback returns a context that makes a failed try call hook after
// its rollback and before the statement that records the failure.
func WithAfterRollback(ctx context.Context, hook func()) context.Context {
	return context.WithValue(ctx, afterRollbackKey{}, hook)
}
