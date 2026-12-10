package llm

import (
	"context"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// SetWait replaces the wait between two tries, so a test does not sleep.
func SetWait(s *Service, fn func(ctx context.Context, d time.Duration) error) { s.wait = fn }

// SetFailSettle makes the write of step 4 fail with the error of fn (ADR 0053 section 7.2).
func SetFailSettle(s *Service, fn func() error) { s.failSettle = fn }

// WorkWith adds the jobs of the service with a periodic function of the test.
func WorkWith(s *Service, w *jobs.Worker, periodic func(time.Duration, jobs.Args)) {
	s.work(w, periodic)
}

// RunPruneJob runs the function of the job llm.prune.
func RunPruneJob(ctx context.Context, s *Service) error {
	return s.pruneJob(ctx, jobs.Job[pruneArgs]{})
}

// SetFailAdmitCommit makes the commit of an admission return the error of fn
// after the commit is done, as when the reply of the database is lost.
func SetFailAdmitCommit(s *Service, fn func() error) { s.failAdmitCommit = fn }
