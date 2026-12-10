package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/audit"
)

// Run processes rules in name order. It returns committed counts, including partial runs.
// A failed rule does not stop other rules. The budget applies to the whole run.
func (r *Registry) Run(ctx context.Context) (map[string]int64, error) {
	deadline := r.now().Add(r.budget)
	counts := map[string]int64{}
	var errs []error
	for _, v := range r.snapshot() {
		n, result, err := r.runRule(ctx, v, deadline)
		counts[v.Name] = n
		if err != nil {
			err = failure(v.Name, err)
			errs = append(errs, err)
			r.logger.ErrorContext(ctx, "retention rule failed", "rule", v.Name, "error", err)
		}
		r.metrics.record(ctx, v, n, result)
	}
	return counts, errors.Join(errs...)
}

func (r *Registry) runRule(ctx context.Context, v Rule, deadline time.Time) (count int64, result string, err error) {
	result = "error"
	if r.pool == nil {
		return 0, result, errors.New("the database pool is nil")
	}
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return 0, result, err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('spinup.retention:' || $1, 0))`, v.Name).Scan(&locked); err != nil {
		// A lost answer can leave a session lock. Discard this connection.
		r.discard(conn)
		return 0, result, err
	}
	if !locked {
		return 0, "skipped", nil
	}
	defer func() {
		if unlockErr := r.unlock(ctx, conn, v.Name); unlockErr != nil {
			err = errors.Join(err, unlockErr)
			result = "error"
		}
	}()
	date, err := r.checkRule(ctx, conn, v)
	if err != nil {
		return 0, result, err
	}
	now := r.now()
	periods := map[int64]time.Duration{}
	if v.TenantPeriod != nil {
		periods, err = v.TenantPeriod(ctx, conn)
		if err != nil {
			return 0, result, err
		}
	}
	ids := make([]int64, 0, len(periods))
	for id, period := range periods {
		if period < time.Hour || period > 3650*24*time.Hour {
			return 0, result, fmt.Errorf("the period for tenant %d is outside one hour to 3650 days", id)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ctx = audit.WithActor(ctx, audit.System(audit.SourceJob, "retention:"+v.Name))
	// A nil tenant applies the default cut. Its exclusion list is never NULL.
	for index := -1; index < len(ids); index++ {
		period := v.Period
		var tenant *int64
		if index >= 0 {
			tenant = &ids[index]
			period = periods[*tenant]
		}
		before := now.Add(-period)
		var cursor int64
		for {
			if err := ctx.Err(); err != nil {
				return count, "error", err
			}
			if !r.now().Before(deadline) {
				return count, "partial", nil
			}
			var n int
			if v.Func != nil {
				n, err = v.Func(ctx, before, r.batch)
				if n < 0 || n > r.batch {
					err = errors.Join(err, fmt.Errorf("the function returned %d rows for a batch of %d", n, r.batch))
					n = 0
				}
			} else {
				n, cursor, err = r.batchSQL(ctx, conn, v, date, before, tenant, ids, cursor)
			}
			count += int64(n)
			if err != nil {
				return count, "error", err
			}
			if n < r.batch {
				break
			}
		}
	}
	return count, "ok", nil
}

func (r *Registry) discard(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = conn.Hijack().Close(ctx)
}

func (r *Registry) unlock(ctx context.Context, conn *pgxpool.Conn, name string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var unlocked bool
	err := conn.QueryRow(cleanup, `SELECT pg_advisory_unlock(hashtextextended('spinup.retention:' || $1, 0))`, name).Scan(&unlocked)
	if err != nil || !unlocked {
		r.discard(conn)
		if err == nil {
			err = errors.New("the session did not hold the rule lock")
		}
		return fmt.Errorf("cannot release the rule lock: %w", err)
	}
	return nil
}

// batchSQL uses only identifiers proved by checkRule on this connection.
func (r *Registry) batchSQL(ctx context.Context, conn *pgxpool.Conn, v Rule, date bool, before time.Time, tenant *int64, ids []int64, cursor int64) (int, int64, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, cursor, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err := tx.Exec(ctx, `SET LOCAL spinup.audit_values = 'off'`); err != nil {
		return 0, cursor, err
	}
	if err := audit.Bind(ctx, tx); err != nil {
		return 0, cursor, err
	}
	var cut any = before
	if date {
		cut = before.UTC().Format(time.DateOnly)
	}
	table := pgx.Identifier{"public", v.Table}.Sanitize()
	predicate := pgx.Identifier{v.TimeColumn}.Sanitize() + " < $1"
	if v.Where != "" {
		predicate += " AND (" + v.Where + ")"
	}
	args := []any{cut, r.batch}
	tenantColumn := pgx.Identifier{"tenant_id"}.Sanitize()
	if tenant != nil {
		predicate += " AND " + tenantColumn + " = $3"
		args = append(args, *tenant)
	} else if v.TenantPeriod != nil {
		predicate += " AND " + tenantColumn + " <> ALL($3::bigint[])"
		args = append(args, ids)
	}
	if v.Action == MarkTenants {
		return r.markBatch(ctx, tx, v, table, predicate, args, cursor)
	}
	var sql string
	if v.Action == Clear {
		sets, present := make([]string, 0, len(v.Columns)), make([]string, 0, len(v.Columns))
		for _, col := range v.Columns {
			name := pgx.Identifier{col}.Sanitize()
			sets = append(sets, name+" = NULL")
			present = append(present, name+" IS NOT NULL")
		}
		predicate += " AND (" + strings.Join(present, " OR ") + ")"
		sql = "UPDATE " + table + " SET " + strings.Join(sets, ", ")
	} else {
		sql = "DELETE FROM " + table
	}
	// tableoid keeps identical ctids in different partitions separate.
	sql += " WHERE (tableoid, ctid) IN (SELECT tableoid, ctid FROM " + table + " WHERE " + predicate + " LIMIT $2 FOR UPDATE SKIP LOCKED)"
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return 0, cursor, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, cursor, err
	}
	return int(tag.RowsAffected()), cursor, nil
}

func (r *Registry) markBatch(ctx context.Context, tx pgx.Tx, v Rule, table, predicate string, args []any, cursor int64) (int, int64, error) {
	tenant := pgx.Identifier{"tenant_id"}.Sanitize()
	tenants := pgx.Identifier{"public", "tenants"}.Sanitize()
	id, state := pgx.Identifier{"id"}.Sanitize(), pgx.Identifier{"state"}.Sanitize()
	args = append(args, cursor)
	predicate += fmt.Sprintf(" AND %s > $%d AND %s IN (SELECT %s FROM %s WHERE %s = 'active')", tenant, len(args), tenant, id, tenants, state)
	// Lock one available source row for each distinct tenant. Lock no tenant row:
	// the marker changes that row in its own transaction.
	sql := "SELECT available." + tenant + " FROM (SELECT DISTINCT " + tenant + " FROM " + table +
		" WHERE " + predicate + " ORDER BY " + tenant + " LIMIT $2) AS candidates CROSS JOIN LATERAL (SELECT " + tenant +
		" FROM " + table + " WHERE " + predicate + " AND " + tenant + " = candidates." + tenant +
		" LIMIT 1 FOR UPDATE SKIP LOCKED) AS available ORDER BY available." + tenant
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return 0, cursor, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, cursor, err
	}
	// Release source row locks before the marker runs. Its transaction can touch
	// the source table through app hooks or triggers.
	if err := tx.Commit(ctx); err != nil {
		return 0, cursor, err
	}
	n := 0
	for _, tenantID := range ids {
		if err := r.marker(ctx, tenantID, "retention:"+v.Name); err != nil {
			return n, cursor, err
		}
		n++
		cursor = tenantID
	}
	return n, cursor, nil
}
