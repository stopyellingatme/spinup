package tenants

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

// ExportArgs identifies one archive of one tenant.
type ExportArgs struct {
	TenantID int64 `json:"tenant_id"`
	ExportID int64 `json:"export_id"`
}

func (ExportArgs) Kind() string           { return "tenants.export" }
func (a ExportArgs) Tenant() int64        { return a.TenantID }
func (ExportArgs) Timeout() time.Duration { return 30 * time.Minute }

var errExportTooLarge = errors.New("the compressed archive exceeds the limit")

type exportLimit struct {
	dst       io.Writer
	size, max int64
}

// reconcileExports releases exports whose jobs cannot make another attempt.
func (s *Service) reconcileExports(ctx context.Context, tenantID int64) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE public.tenant_exports e SET state='failed',error='failed',size=NULL,sha256=NULL,ready_at=NULL
WHERE e.tenant_id=$1 AND e.state IN ('queued','running')
AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind='tenants.export' AND j.args->>'tenant_id'=$1::text AND j.args->>'export_id'=e.id::text AND j.state NOT IN ('discarded','cancelled','completed'))
AND pg_try_advisory_xact_lock(hashtextextended('tenants.export:' || e.id::text,0)) RETURNING e.id`, tenantID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.Exec(ctx, `DELETE FROM public.tenant_export_parts WHERE export_id=$1`, id); err != nil {
				return err
			}
			if err := s.event(ctx, tx, tenantID, "tenant.export_failed", map[string]any{"export_id": id, "error": "failed"}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *exportLimit) Write(p []byte) (int, error) {
	if w.max > 0 && int64(len(p)) > w.max-w.size {
		return 0, errExportTooLarge
	}
	n, err := w.dst.Write(p)
	w.size += int64(n)
	return n, err
}

func (s *Service) export(ctx context.Context, tenantID, exportID int64) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return exportFailure()
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('tenants.export:' || $1::text,0))`, fmt.Sprint(exportID)).Scan(&locked); err != nil {
		return exportFailure()
	}
	if !locked {
		return jobs.Snooze(time.Minute)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanup, `SELECT pg_advisory_unlock(hashtextextended('tenants.export:' || $1::text,0))`, fmt.Sprint(exportID)); err != nil {
			_ = conn.Conn().Close(cleanup)
		}
	}()
	var state string
	var code *string
	var at time.Time
	err = conn.QueryRow(ctx, `SELECT e.state,e.error,e.created_at FROM public.tenant_exports e JOIN public.tenants t ON t.id=e.tenant_id WHERE e.tenant_id=$1 AND e.id=$2 AND t.state IN ('active','marked')`, tenantID, exportID).Scan(&state, &code, &at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (state == "ready" || (code != nil && *code == "too_large"))) {
		return nil
	}
	if err != nil {
		return exportFailure()
	}
	// A retry yields to a newer request after a failed attempt.
	tag, err := conn.Exec(ctx, `UPDATE public.tenant_exports SET state='running',error=NULL WHERE tenant_id=$1 AND id=$2 AND NOT EXISTS (SELECT 1 FROM public.tenant_exports other WHERE other.tenant_id=$1 AND other.id<>$2 AND other.state IN ('queued','running'))`, tenantID, exportID)
	if err != nil {
		return exportFailure()
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	workErr := s.buildExport(ctx, conn, tenantID, exportID, at)
	if workErr == nil {
		return nil
	}
	failureCode := "failed"
	if errors.Is(workErr, errExportTooLarge) {
		failureCode = "too_large"
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.exportTx(cleanup, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(cleanup, `DELETE FROM public.tenant_export_parts WHERE export_id=$1`, exportID); err != nil {
			return err
		}
		if _, err := tx.Exec(cleanup, `UPDATE public.tenant_exports SET state='failed',error=$3,size=NULL,sha256=NULL,ready_at=NULL WHERE tenant_id=$1 AND id=$2`, tenantID, exportID, failureCode); err != nil {
			return err
		}
		return s.event(cleanup, tx, tenantID, "tenant.export_failed", map[string]any{"export_id": exportID, "error": failureCode})
	}); err != nil {
		return exportFailure()
	}
	if failureCode == "too_large" {
		return nil
	}
	return exportFailure()
}

func exportFailure() error {
	return errors.New("tenants: cannot build the export because archive creation or storage failed\nTry: check the database, migrations, and available disk space")
}

func (s *Service) exportTx(ctx context.Context, conn *pgxpool.Conn, fn func(pgx.Tx) error) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if s.audit {
		if err := audit.Bind(ctx, tx); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) buildExport(ctx context.Context, conn *pgxpool.Conn, tenantID, exportID int64, at time.Time) error {
	if err := s.pruneExportTemps(ctx); err != nil {
		return err
	}
	f, err := os.CreateTemp("", exportTempPattern())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	hash := sha256.New()
	limit := &exportLimit{dst: io.MultiWriter(f, hash), max: s.exportMaxBytes}
	if err := s.writeArchiveWith(ctx, conn, tenantID, at, limit); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return s.exportTx(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM public.tenant_export_parts WHERE export_id=$1`, exportID); err != nil {
			return err
		}
		buf := make([]byte, 1048576)
		for seq := 0; ; seq++ {
			n, err := io.ReadFull(f, buf)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO public.tenant_export_parts(export_id,seq,data) VALUES($1,$2,$3)`, exportID, seq, buf[:n]); err != nil {
				return err
			}
		}
		digest := fmt.Sprintf("%x", hash.Sum(nil))
		if _, err := tx.Exec(ctx, `UPDATE public.tenant_exports SET state='ready',error=NULL,size=$3,sha256=$4,ready_at=$5 WHERE tenant_id=$1 AND id=$2`, tenantID, exportID, limit.size, digest, s.now().UTC()); err != nil {
			return err
		}
		return s.event(ctx, tx, tenantID, "tenant.export_ready", map[string]any{"export_id": exportID, "size": limit.size, "sha256": digest})
	})
}

func (s *Service) writeExportFile(ctx context.Context, id int64, path, reason string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("tenants: cannot create the archive because the path exists or is not readable\nTry: use a new path in a writable directory")
	}
	f, err := os.CreateTemp(filepath.Dir(path), exportTempPattern())
	if err != nil {
		return errors.New("tenants: cannot create the archive because the path exists or is not writable\nTry: use a new path in a writable directory")
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		return s.event(ctx, tx, id, "tenant.export_requested", map[string]any{"reason": reason})
	}); err != nil {
		return publicFailure("record the export request", err)
	}
	hash := sha256.New()
	count := &exportLimit{dst: io.MultiWriter(f, hash)}
	if err := s.writeArchive(ctx, id, s.now().UTC().Truncate(time.Second), count); err != nil {
		return publicFailure("write the export file", err)
	}
	if err := f.Sync(); err != nil {
		return errors.New("tenants: cannot save the archive because the file write failed\nTry: check the available disk space")
	}
	if err := f.Close(); err != nil {
		return errors.New("tenants: cannot close the archive because the file write failed\nTry: check the output destination")
	}
	// A hard link publishes the complete file atomically and refuses an existing path.
	if err := os.Link(f.Name(), path); err != nil {
		return errors.New("tenants: cannot publish the archive because the path exists or the directory does not support file links\nTry: use a new path in a writable directory that supports file links")
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		return s.event(ctx, tx, id, "tenant.export_ready", map[string]any{"reason": reason, "size": count.size, "sha256": fmt.Sprintf("%x", hash.Sum(nil))})
	}); err != nil {
		return publicFailure("record the completed export", err)
	}
	complete = true
	return nil
}
