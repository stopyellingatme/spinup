// Package tenants serves the tenant list for operators.
package tenants

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	pool  *pgxpool.Pool
	plans Plans
	entry bool
	audit bool
}

// New creates a service that uses pool.
func New(pool *pgxpool.Pool, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("tenants: cannot create the service because the database pool is nil\nTry: pass the database pool")
	}
	s := &Service{pool: pool}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}
