// Package tenants manages the lifecycle of tenants and their operator list.
package tenants

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/telemetry"
	"go.opentelemetry.io/otel/metric"
)

// Querier runs a query through a pool, a connection, or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Plans returns a plan for each tenant in ids that has an entitlement.
type Plans func(ctx context.Context, q Querier, ids []int64) (map[int64]string, error)

// Option configures a Service.
type Option func(*Service)

// WithPlans sets the plan source. Without it, plan is null.
func WithPlans(p Plans) Option { return func(s *Service) { s.plans = p } }

// WithEntry enables the entry flag. Pass it when auth.WithEntry is enabled.
func WithEntry() Option { return func(s *Service) { s.entry = true } }

// WithAudit enables audit events. The app needs the audit module.
func WithAudit() Option { return func(s *Service) { s.audit = true } }

// Service reads tenants for operator routes.
type Service struct {
	pool           *pgxpool.Pool
	plans          Plans
	entry          bool
	audit          bool
	markCheck      MarkCheck
	wait           time.Duration
	now            func() time.Time
	logger         *slog.Logger
	deleteList     string
	env            string
	drain          time.Duration
	exportMaxBytes int64
	exportDays     int64
	auditFileDays  int64
	mu             sync.Mutex
	hooks          []Hook
	working        bool
	jobs           *jobs.Client
	failures       metric.Int64Counter
	exportFile     func(context.Context, int64, string, string) error
	exportTables   map[string]bool
	exportColumns  map[string][]string
}

// New creates a service that uses pool.
func New(pool *pgxpool.Pool, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("tenants: cannot create the service because the database pool is nil\nTry: pass the database pool")
	}
	s := &Service{pool: pool, now: time.Now, logger: slog.Default(), deleteList: os.Getenv("TENANT_DELETE_LIST"), env: os.Getenv("SPINUP_ENV")}
	if err := s.configure(); err != nil {
		return nil, err
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.wait <= 0 || s.now == nil || s.logger == nil {
		return nil, errors.New("tenants: cannot create the service because an option is invalid\nTry: pass a positive wait, a clock, and a logger")
	}
	var err error
	s.jobs, err = jobs.New(pool)
	if err != nil {
		return nil, err
	}
	s.failures, err = telemetry.Meter("github.com/stopyellingatme/spinup/kit/x/tenants").Int64Counter("tenants.removal.failures")
	if err != nil {
		return nil, errors.New("tenants: cannot create the failure counter\nTry: check the telemetry configuration")
	}
	s.exportFile = s.writeExportFile
	return s, nil
}
