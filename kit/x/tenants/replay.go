package tenants

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

// Replay applies a validated delete list to a restored database, without vendor hooks.
// It writes warnings and the replay counts to out. Audit files use the list directory.
func (s *Service) Replay(ctx context.Context, path string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	var lines []deletion
	err := s.withDeleteListLock(ctx, func() error {
		file, err := os.Open(path)
		if err != nil {
			return errors.New("tenants: cannot open the replay file\nTry: check --file and its read permissions")
		}
		var readErr error
		lines, readErr = readDeletions(file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return errors.New("tenants: cannot close the replay file\nTry: check the file system before replaying")
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Keep the earliest record if a list contains a duplicate tenant.
	byID := map[int64]deletion{}
	var largest int64
	for _, d := range lines {
		if old, ok := byID[d.TenantID]; !ok || d.RemovedAt.Before(old.RemovedAt) {
			byID[d.TenantID] = d
		}
		largest = max(largest, d.TenantID)
	}
	if largest > 0 {
		if err := s.advanceSequence(ctx, largest); err != nil {
			return publicFailure("advance the tenant sequence", err)
		}
	}
	ids := make([]int64, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var replayed, gone, skipped int
	for _, id := range ids {
		result, err := s.replayOne(ctx, byID[id], path)
		if err != nil {
			var snooze *river.JobSnoozeError
			if errors.As(err, &snooze) {
				return errors.New("tenants: cannot replay because another removal holds the tenant lock\nTry: wait for that removal and replay again")
			}
			return err
		}
		switch result {
		case "replayed":
			replayed++
		case "gone":
			gone++
		case "skipped":
			skipped++
			if _, err := fmt.Fprintf(out, "warning: tenant %d was created after its listed removal and was skipped\n", id); err != nil {
				return commandOutputError()
			}
		}
	}
	if _, err := fmt.Fprintf(out, "replayed %d removals, %d already gone, %d skipped\n", replayed, gone, skipped); err != nil {
		return commandOutputError()
	}
	return nil
}

func (s *Service) advanceSequence(ctx context.Context, id int64) error {
	var schema, name string
	err := s.pool.QueryRow(ctx, `SELECT ns.nspname,seq.relname FROM pg_catalog.pg_class seq JOIN pg_catalog.pg_namespace ns ON ns.oid=seq.relnamespace WHERE seq.oid=pg_get_serial_sequence('public.tenants','id')::regclass`).Scan(&schema, &name)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('public.tenants','id'),$1,true) WHERE $1>(SELECT last_value FROM `+pgx.Identifier{schema, name}.Sanitize()+`)`, id)
	return err
}

func (s *Service) replayOne(ctx context.Context, d deletion, path string) (string, error) {
	result := ""
	err := s.withRemovalLock(ctx, d.TenantID, func() error {
		var created time.Time
		exists := true
		err := s.inTx(ctx, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `SELECT created_at FROM tenants WHERE id=$1 FOR UPDATE`, d.TenantID).Scan(&created)
			if errors.Is(err, pgx.ErrNoRows) {
				exists = false
				return nil
			}
			if err != nil {
				return err
			}
			if created.After(d.RemovedAt) {
				result = "skipped"
				return nil
			}
			now := s.now().UTC()
			if _, err := tx.Exec(ctx, `UPDATE tenants SET state='removing',removing_at=$2,delete_after=coalesce(delete_after,$2),delete_requested_by='command:replay' WHERE id=$1`, d.TenantID, now); err != nil {
				return err
			}
			return stopAccess(ctx, tx, d.TenantID, now)
		})
		if err != nil {
			return publicFailure("stop restored tenant access", err)
		}
		if result == "skipped" {
			return nil
		}
		if err := s.finalizeStaleJobs(ctx, d.TenantID); err != nil {
			return s.failure(ctx, d.TenantID, "jobs", err)
		}
		if err := s.deleteJobs(ctx, d.TenantID, 0); err != nil {
			return s.failure(ctx, d.TenantID, "jobs", err)
		}
		if exists {
			if err := s.deleteTenant(ctx, d.TenantID, 0, true); err != nil {
				return s.failure(ctx, d.TenantID, "delete", err)
			}
			result = "replayed"
		} else {
			result = "gone"
		}
		return s.finishAt(ctx, d.TenantID, path)
	})
	return result, err
}

// finalizeStaleJobs cancels each running River row of a listed tenant. The replay runs on a
// restored database before a worker serves it (ADR 0056 section 8.5), so such a row is a copy
// of a job that ran when the backup was taken. River does not delete a running row, and the
// normal removal keeps that guard for live workers.
func (s *Service) finalizeStaleJobs(ctx context.Context, tenantID int64) error {
	fragment := fmt.Sprintf(`{"tenant_id":%d}`, tenantID)
	_, err := s.pool.Exec(ctx, `UPDATE river_job SET state='cancelled',finalized_at=now() WHERE state='running' AND (metadata @> $1::jsonb OR args @> $1::jsonb)`, fragment)
	return err
}
