package tenants

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// RemoveArgs identifies a tenant removal. The job has a thirty-minute deadline.
type RemoveArgs struct {
	TenantID int64 `json:"tenant_id"`
}

func (RemoveArgs) Kind() string           { return "tenants.remove" }
func (a RemoveArgs) Tenant() int64        { return a.TenantID }
func (RemoveArgs) Timeout() time.Duration { return 30 * time.Minute }

type dueArgs struct {
	At time.Time `json:"at"`
}

func (dueArgs) Kind() string { return "tenants.due" }

// Work registers the due scan, removal jobs, and export jobs. Call it once before the worker starts.
// Register all hooks first. The due scan runs hourly, at minute seven.
func (s *Service) Work(w *jobs.Worker) {
	s.mu.Lock()
	if s.working {
		s.mu.Unlock()
		panic("tenants: Work was called twice\nTry: register the service with one worker")
	}
	s.working = true
	s.mu.Unlock()
	if err := s.pruneExportTemps(context.Background()); err != nil {
		s.logger.Error("tenant export cleanup failed because temporary artifacts could not be removed\nTry: check the temporary directory permissions", "error", err)
	}
	jobs.Register(w, func(ctx context.Context, _ jobs.Job[dueArgs]) error { return s.ScanDue(ctx) })
	jobs.RegisterTenant(w, func(ctx context.Context, id int64, j jobs.Job[RemoveArgs]) error { return s.remove(ctx, id, j.ID) }, jobs.AnyTenantState())
	jobs.RegisterTenant(w, func(ctx context.Context, id int64, j jobs.Job[ExportArgs]) error {
		return s.export(ctx, id, j.Args.ExportID)
	})
	jobs.CalendarJob(w, jobs.Hourly(7), func(at time.Time) dueArgs { return dueArgs{At: at} })
}

func liveRemoval(o *river.InsertOpts) {
	o.UniqueOpts.ByArgs = true
	o.UniqueOpts.ByState = []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}
	o.MaxAttempts = 10
}

// ScanDue stops access for due tenants and queues every unfinished removal atomically.
func (s *Service) ScanDue(ctx context.Context) error {
	now := s.now().UTC()
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE tenants SET state='removing',removing_at=$1 WHERE state='marked' AND delete_after<=$1 RETURNING id`, now)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := stopAccess(ctx, tx, id, now); err != nil {
				return err
			}
			if err := s.event(ctx, tx, id, "tenant.removing", nil); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT id FROM tenants WHERE state='removing' UNION SELECT tenant_id FROM tenant_removals ORDER BY 1`)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := s.jobs.InsertTx(ctx, tx, RemoveArgs{TenantID: id}, liveRemoval); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return s.failure(ctx, 0, "due", err)
	}
	return nil
}

func stopAccess(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE tenant_id=$1`, id); err != nil {
		return err
	}
	var keys bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.api_keys') IS NOT NULL`).Scan(&keys); err != nil {
		return err
	}
	if keys {
		if _, err := tx.Exec(ctx, `DELETE FROM api_keys WHERE tenant_id=$1`, id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE operator_entries SET ended_at=$2,end_cause='tenant_removed' WHERE tenant_id=$1 AND ended_at IS NULL`, id, now)
	return err
}

func (s *Service) remove(ctx context.Context, id, jobID int64) error {
	return s.withRemovalLock(ctx, id, func() error { return s.removeLocked(ctx, id, jobID) })
}

func (s *Service) withRemovalLock(ctx context.Context, id int64, fn func() error) error {
	// A session lock serializes a job with a replacement job or a replay.
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return s.failure(ctx, id, "lock", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('tenants.remove:' || $1::text,0))`, fmt.Sprint(id)).Scan(&locked); err != nil {
		return s.failure(ctx, id, "lock", err)
	}
	if !locked {
		return jobs.Snooze(time.Minute)
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := conn.Exec(unlock, `SELECT pg_advisory_unlock(hashtextextended('tenants.remove:' || $1::text,0))`, fmt.Sprint(id))
		if err != nil {
			_ = conn.Conn().Close(unlock)
		}
	}()
	return fn()
}

func (s *Service) removeLocked(ctx context.Context, id, jobID int64) error {
	var state string
	var removingAt *time.Time
	err := s.pool.QueryRow(ctx, `SELECT state,removing_at FROM tenants WHERE id=$1`, id).Scan(&state, &removingAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.finish(ctx, id)
	}
	if err != nil {
		return s.failure(ctx, id, "read", err)
	}
	if state != "removing" {
		return jobs.Cancel(errors.New("tenants: the tenant is not in the state removing\nTry: mark the tenant and wait for the due scan"))
	}
	if removingAt == nil {
		return s.failure(ctx, id, "drain", errors.New("the removal time is missing"))
	}
	if remaining := removingAt.Add(s.drain).Sub(s.now()); remaining > 0 {
		return jobs.Snooze(remaining)
	}
	var running bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM river_job WHERE id<>$2 AND state='running' AND (metadata @> $1::jsonb OR args @> $1::jsonb))`, fmt.Sprintf(`{"tenant_id":%d}`, id), jobID).Scan(&running); err != nil {
		return s.failure(ctx, id, "drain", err)
	}
	if running {
		return jobs.Snooze(time.Minute)
	}
	for _, h := range s.orderedHooks() {
		var skip bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_removal_skips WHERE tenant_id=$1 AND hook=$2)`, id, h.Name).Scan(&skip); err != nil {
			return s.failure(ctx, id, h.Name, err)
		}
		if !skip {
			if err := h.Run(ctx, id); err != nil {
				return s.failure(ctx, id, h.Name, err)
			}
		}
	}
	if err := s.deleteJobs(ctx, id, jobID); err != nil {
		return s.failure(ctx, id, "jobs", err)
	}
	if err := s.appendDeletion(ctx, deletion{V: 1, TenantID: id, RemovedAt: s.now().UTC()}); err != nil {
		_ = s.failure(ctx, id, "delete_list", err)
		return err
	}
	if err := s.deleteTenant(ctx, id, jobID, false); err != nil {
		safe := s.failure(ctx, id, "delete", err)
		var blocked *tableBlocked
		if errors.As(err, &blocked) {
			return blocked
		}
		return safe
	}
	return s.finish(ctx, id)
}

func (s *Service) deleteJobs(ctx context.Context, id, keep int64) error {
	return s.inTx(ctx, func(tx pgx.Tx) error { _, err := s.jobs.DeleteTenantJobs(ctx, tx, id, keep); return err })
}

type tableBlocked struct {
	table  string
	tenant int64
}

func (e *tableBlocked) Error() string {
	return fmt.Sprintf("tenants: the table %s still holds rows of tenant %d\nTry: run the cleanup of that table, then the job tries again", e.table, e.tenant)
}

type reference struct{ schema, table, column string }

func nonCascade(ctx context.Context, q Querier) ([]reference, error) {
	rows, err := q.Query(ctx, `SELECT ns.nspname,rel.relname,att.attname
 FROM pg_catalog.pg_constraint fk
 JOIN pg_catalog.pg_class rel ON rel.oid=fk.conrelid
 JOIN pg_catalog.pg_namespace ns ON ns.oid=rel.relnamespace
 CROSS JOIN LATERAL unnest(fk.conkey,fk.confkey) AS keys(child,parent)
 JOIN pg_catalog.pg_attribute att ON att.attrelid=fk.conrelid AND att.attnum=keys.child
 JOIN pg_catalog.pg_attribute target ON target.attrelid=fk.confrelid AND target.attnum=keys.parent
 WHERE fk.contype='f' AND fk.confrelid='public.tenants'::regclass AND fk.confdeltype<>'c' AND target.attname='id'
 ORDER BY ns.nspname,rel.relname,att.attname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reference, error) {
		var r reference
		err := row.Scan(&r.schema, &r.table, &r.column)
		return r, err
	})
}

func (s *Service) deleteTenant(ctx context.Context, id, jobID int64, replay bool) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL spinup.audit_values='off'`); err != nil {
			return err
		}
		refs, err := nonCascade(ctx, tx)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			table := pgx.Identifier{ref.schema, ref.table}.Sanitize()
			column := pgx.Identifier{ref.column}.Sanitize()
			if replay {
				if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+column+`=$1`, id); err != nil {
					return err
				}
			} else {
				var exists bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE `+column+`=$1)`, id).Scan(&exists); err != nil {
					return err
				}
				if exists {
					return &tableBlocked{table: ref.table, tenant: id}
				}
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_removals(tenant_id,removed_at,job_id) VALUES($1,$2,NULLIF($3,0)) ON CONFLICT(tenant_id) DO NOTHING`, id, s.now().UTC(), jobID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM tenants WHERE id=$1 AND state='removing'`, id)
		return err
	})
}
