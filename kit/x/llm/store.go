package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

// staleAfter is the age of a reservation that no live call holds (ADR 0053 section 7.9).
const staleAfter = time.Hour

// pruneEvery is the interval of the job llm.prune (section 7.8).
const pruneEvery = 24 * time.Hour

// reservation is one row of llm_reservations.
type reservation struct {
	id  int64
	day string
}

// usageDelta is the change of one use row.
type usageDelta struct {
	requests, failures, input, output, uncertain int64
}

// Each statement of a call has the tenant predicate tenant_id = $1.
const (
	sqlLock = `SELECT pg_advisory_xact_lock(hashtext('llm:tenant:' || $1::bigint))`

	// sqlCount is the count of ADR 0053 section 7.6. One statement reads both
	// tables in one snapshot.
	sqlCount = `SELECT
  (SELECT coalesce(sum(input_tokens + output_tokens + uncertain_tokens), 0)::bigint FROM llm_usage WHERE tenant_id = $1 AND day = $2::date)
+ (SELECT coalesce(sum(tokens), 0)::bigint FROM llm_reservations WHERE tenant_id = $1 AND day = $2::date)`

	sqlReserve = `INSERT INTO llm_reservations (tenant_id, day, provider, model, purpose, tokens, created_at)
VALUES ($1, $2::date, $3, $4, $5, $6, $7) RETURNING id`

	sqlRelease = `DELETE FROM llm_reservations WHERE tenant_id = $1 AND id = $2`

	sqlAdd = `INSERT INTO llm_usage AS u (tenant_id, day, provider, model, purpose, requests, failures, input_tokens, output_tokens, uncertain_tokens)
VALUES ($1, $2::date, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (tenant_id, day, provider, model, purpose) DO UPDATE SET
    requests = u.requests + EXCLUDED.requests,
    failures = u.failures + EXCLUDED.failures,
    input_tokens = u.input_tokens + EXCLUDED.input_tokens,
    output_tokens = u.output_tokens + EXCLUDED.output_tokens,
    uncertain_tokens = u.uncertain_tokens + EXCLUDED.uncertain_tokens
WHERE u.tenant_id = $1`

	sqlUsageOf = `SELECT day, sum(requests)::bigint, sum(failures)::bigint, sum(input_tokens)::bigint, sum(output_tokens)::bigint, sum(uncertain_tokens)::bigint
FROM llm_usage WHERE tenant_id = $1 AND day BETWEEN $2::date AND $3::date
GROUP BY day ORDER BY day`

	// sqlMove moves each old reservation into the use record (section 7.9).
	// It works on each tenant, so it has no tenant predicate: the prune job
	// settles the reservations of each process that stopped. One statement is
	// one transaction, and the count of a day does not change.
	sqlMove = `WITH moved AS (
    DELETE FROM llm_reservations WHERE created_at < $1 RETURNING tenant_id, day, provider, model, purpose, tokens
)
INSERT INTO llm_usage AS u (tenant_id, day, provider, model, purpose, failures, uncertain_tokens)
SELECT tenant_id, day, provider, model, purpose, count(*), sum(tokens) FROM moved
GROUP BY tenant_id, day, provider, model, purpose
ON CONFLICT (tenant_id, day, provider, model, purpose) DO UPDATE SET
    failures = u.failures + EXCLUDED.failures,
    uncertain_tokens = u.uncertain_tokens + EXCLUDED.uncertain_tokens`

	// sqlDeleteOld deletes the use rows older than the retention. It works on
	// each tenant, so it has no tenant predicate. The retention is at least 30
	// days, so the row of the current day stays.
	sqlDeleteOld = `DELETE FROM llm_usage WHERE day < $1::date`
)

func utcDay(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// admit is step 2 of ADR 0053 section 7.1: in one transaction it takes the lock
// of the tenant, reads the count of the day, and inserts the reservation.
func (s *Service) admit(ctx context.Context, c *call) (*reservation, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, admitError(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, sqlLock, c.tenant); err != nil {
		return nil, admitError(err)
	}
	if err := db.TenantActive(ctx, tx, c.tenant); err != nil {
		return nil, err
	}
	// The clock is read after the lock. An admission that waits for the lock
	// across midnight then counts against the new day.
	now := s.now().UTC()
	day := utcDay(now)
	var count int64
	if err := tx.QueryRow(ctx, sqlCount, c.tenant, day).Scan(&count); err != nil {
		return nil, admitError(err)
	}
	if count+c.reserve > c.limit {
		return nil, ErrDailyLimit
	}
	r := &reservation{day: day}
	if err := tx.QueryRow(ctx, sqlReserve, c.tenant, day, c.provider, c.model, c.purpose, c.reserve, now).Scan(&r.id); err != nil {
		// The foreign key proves that the tenant exists before the kit spends money for it.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return nil, ErrTenantNotFound
		}
		return nil, admitError(err)
	}
	err = tx.Commit(ctx)
	if err == nil && s.failAdmitCommit != nil {
		err = s.failAdmitCommit()
	}
	if err != nil {
		// The commit can be done when its reply is lost. The service makes no
		// call for this reservation, so it deletes it. When the commit failed,
		// the delete finds no row.
		s.release(ctx, c, r)
		return nil, admitError(err)
	}
	return r, nil
}

// readmit checks a retry that keeps its reservation after a certain failure.
// The check commits before the next vendor call.
func (s *Service) readmit(ctx context.Context, tenantID int64) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return db.TenantActive(ctx, tx, tenantID)
	})
	if err == nil || errors.Is(err, db.ErrTenantNotActive) {
		return err
	}
	return admitError(err)
}

// release deletes the reservation of an admission whose commit returned an
// error, in a new short transaction. A failed delete leaves the reservation to
// the prune job, which moves it into the use record (section 7.9).
func (s *Service) release(ctx context.Context, c *call, r *reservation) {
	ctx, cancel := writeContext(ctx)
	defer cancel()
	if _, err := s.pool.Exec(ctx, sqlRelease, c.tenant, r.id); err != nil {
		s.log.Error("llm: the reservation of an admission with a commit error was not deleted. It counts for the day until the prune moves it. Try: check the database",
			slog.Int64("tenant_id", c.tenant), slog.Int64("reservation_id", r.id), slog.String("error", err.Error()))
	}
}

func admitError(err error) error {
	return fmt.Errorf("llm: the admission of the call failed: %w.\nTry: check the database and the kit migration 00024_llm_usage.sql", err)
}

// settle deletes the reservation, when res is not nil, and adds d to the use row
// of the day of the call, in one transaction. A reservation that the prune job
// moved first is gone: settle then still adds d and writes one warning.
func (s *Service) settle(ctx context.Context, c *call, res *reservation, model string, d usageDelta) error {
	ctx, cancel := writeContext(ctx)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if res != nil {
			tag, err := tx.Exec(ctx, sqlRelease, c.tenant, res.id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				s.log.Warn("llm: the reservation of a call was moved before its settle, so the call counts two times. Try: check for calls that take more than one hour",
					slog.Int64("tenant_id", c.tenant), slog.Int64("reservation_id", res.id))
			}
		}
		_, err := tx.Exec(ctx, sqlAdd, c.tenant, c.day, c.provider, model, c.purpose, d.requests, d.failures, d.input, d.output, d.uncertain)
		return err
	})
}

// Usage is the use of a tenant in one UTC day.
type Usage struct {
	Day                       time.Time
	Requests, Failures        int64
	InputTokens, OutputTokens int64
	// UncertainTokens is the charge for tries whose answer did not arrive (ADR 0053 section 5.5).
	UncertainTokens int64
}

// UsageOf returns the use of a tenant for each UTC day from the day of from to the day of to, the oldest first.
// A day with no row has no entry.
func (s *Service) UsageOf(ctx context.Context, tenantID int64, from, to time.Time) ([]Usage, error) {
	if tenantID <= 0 {
		return nil, errBadTenant
	}
	rows, err := s.pool.Query(ctx, sqlUsageOf, tenantID, utcDay(from), utcDay(to))
	if err != nil {
		return nil, usageError(err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Usage, error) {
		var u Usage
		err := row.Scan(&u.Day, &u.Requests, &u.Failures, &u.InputTokens, &u.OutputTokens, &u.UncertainTokens)
		u.Day = time.Date(u.Day.Year(), u.Day.Month(), u.Day.Day(), 0, 0, 0, 0, time.UTC)
		return u, err
	})
	if err != nil {
		return nil, usageError(err)
	}
	return out, nil
}

func usageError(err error) error {
	return fmt.Errorf("llm: the use record could not be read: %w.\nTry: check the database and the kit migration 00024_llm_usage.sql", err)
}

// Prune deletes the use rows that are older than the retention, and it moves each old reservation
// into the use record (ADR 0053 section 7.9). It returns the number of deleted use rows.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	now := s.now().UTC()
	moved, err := s.pool.Exec(ctx, sqlMove, now.Add(-staleAfter))
	if err != nil {
		return 0, pruneError(err)
	}
	if n := moved.RowsAffected(); n > 0 {
		s.log.Info("llm: the prune moved the reservations of stopped calls into the use record as uncertain tokens",
			slog.Int64("use_rows", n))
	}
	cutoff := now.AddDate(0, 0, -s.retentionDays)
	tag, err := s.pool.Exec(ctx, sqlDeleteOld, utcDay(cutoff))
	if err != nil {
		return 0, pruneError(err)
	}
	return tag.RowsAffected(), nil
}

func pruneError(err error) error {
	return fmt.Errorf("llm: the prune of the use record failed: %w.\nTry: check the database. The job runs again in one day", err)
}

// pruneArgs are the arguments of the job llm.prune.
type pruneArgs struct{}

func (pruneArgs) Kind() string { return "llm.prune" }

// Work adds the daily prune job to the worker.
func (s *Service) Work(w *jobs.Worker) { s.work(w, w.PeriodicOnStart) }

func (s *Service) work(w *jobs.Worker, periodic func(time.Duration, jobs.Args)) {
	jobs.Register(w, s.pruneJob)
	periodic(pruneEvery, pruneArgs{})
}

func (s *Service) pruneJob(ctx context.Context, _ jobs.Job[pruneArgs]) error {
	_, err := s.Prune(ctx)
	return err
}
