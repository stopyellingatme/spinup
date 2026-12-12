package sms

import (
	"context"
	"io"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// The constants that the tests read.
const (
	KindUpkeep       = kindUpkeep
	ClaimTimeout     = claimTimeout
	KindSettleOrders = kindSettleOrders
)

// KeywordOf returns the keyword of a body by 6.3.
func KeywordOf(body string) Keyword { return keywordOf(body) }

// KeywordFor returns the keyword of a text: the keyword of the adapter wins.
func KeywordFor(in Inbound) Keyword { return keywordFor(in) }

// Upkeep runs the job sms_upkeep one time.
func (s *Service) Upkeep(ctx context.Context) error { return s.upkeep(ctx) }

// WorkWith registers the jobs as Work does, with periodic in place of PeriodicOnStart and of Periodic.
func (s *Service) WorkWith(w *jobs.Worker, periodic func(time.Duration, jobs.Args)) {
	s.work(w, periodic, periodic)
}

// SettleOrders runs the job sms.settle_orders one time.
func (s *Service) SettleOrders(ctx context.Context) error { return s.settleOrders(ctx) }

// RunCommand runs the app command with out as the standard output.
func (s *Service) RunCommand(ctx context.Context, args []string, out io.Writer) error {
	return s.runCommand(ctx, args, out)
}
