package billing

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Querier runs a query through a pool, a connection, or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TenantPlans returns stored plans for ids. A tenant without an entitlement has no key.
func (s *Service) TenantPlans(ctx context.Context, q Querier, ids []int64) (map[int64]string, error) {
	plans := make(map[int64]string)
	if len(ids) == 0 {
		return plans, nil
	}
	if q == nil {
		return nil, fmt.Errorf("billing: cannot read tenant plans because the query source is nil\nTry: pass the database pool or a transaction")
	}
	// ADR 0055 section 5 guards the operator list. Section 2.4 requires this billing source.
	rows, err := q.Query(ctx, `SELECT tenant_id, plan FROM billing_entitlements WHERE tenant_id = ANY($1::bigint[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("billing: cannot read tenant plans: %w\nTry: check the billing migrations and the database connection", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var plan string
		if err := rows.Scan(&id, &plan); err != nil {
			return nil, fmt.Errorf("billing: cannot read a tenant plan: %w\nTry: check the billing schema", err)
		}
		plans[id] = plan
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("billing: cannot finish reading tenant plans: %w\nTry: check the database connection", err)
	}
	return plans, nil
}
