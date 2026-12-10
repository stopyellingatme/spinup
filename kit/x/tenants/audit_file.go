package tenants

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
)

// finish keeps the prune, receipt, and journal removal in one transaction.
// An exported file survives rollback. A retry extends it without losing events.
func (s *Service) finish(ctx context.Context, id int64) error {
	return s.finishAt(ctx, id, s.deleteList)
}

func (s *Service) finishAt(ctx context.Context, id int64, listPath string) error {
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var exists int64
		err := tx.QueryRow(ctx, `SELECT tenant_id FROM tenant_removals WHERE tenant_id=$1 FOR UPDATE`, id).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if s.audit {
			_, digest, err := s.writeAudit(ctx, tx, id, listPath)
			if err != nil {
				return err
			}
			var pruned int64
			if err := tx.QueryRow(ctx, `SELECT audit_prune_tenant($1,'tenant removal')`, id).Scan(&pruned); err != nil {
				return err
			}
			if err := s.event(ctx, tx, id, "tenant.removed", map[string]any{"count": pruned, "sha256": digest}); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM tenant_removals WHERE tenant_id=$1`, id)
		return err
	})
	if err != nil {
		return s.failure(ctx, id, "audit", err)
	}
	return nil
}

func (s *Service) writeAudit(ctx context.Context, q Querier, id int64, listPath string) (int64, string, error) {
	path := filepath.Join(filepath.Dir(listPath), "audit", fmt.Sprintf("tenant-%d.jsonl.gz", id))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tenant-*.gz")
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0600); err != nil {
		return 0, "", err
	}
	hash := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(tmp, hash))
	defer gz.Close()
	var last, count int64
	old, err := os.Open(path)
	if err == nil {
		defer old.Close()
		reader, err := gzip.NewReader(old)
		if err != nil {
			return 0, "", err
		}
		defer reader.Close()
		dec := json.NewDecoder(reader)
		for {
			var raw json.RawMessage
			err := dec.Decode(&raw)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return 0, "", err
			}
			var event audit.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				return 0, "", err
			}
			if event.TenantID != id || event.ID <= last {
				return 0, "", errors.New("the audit file has an invalid event order or tenant")
			}
			if _, err := gz.Write(append(raw, '\n')); err != nil {
				return 0, "", err
			}
			last = event.ID
			count++
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, "", err
	}
	writer := &auditAppender{dst: gz, last: last}
	if _, err := audit.ExportTenant(ctx, q, id, writer); err != nil {
		return 0, "", err
	}
	count += writer.count
	if err := gz.Close(); err != nil {
		return 0, "", err
	}
	if err := tmp.Sync(); err != nil {
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, "", err
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return 0, "", err
	}
	return count, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

type auditAppender struct {
	dst         io.Writer
	last, count int64
}

func (w *auditAppender) Write(raw []byte) (int, error) {
	var event audit.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return 0, err
	}
	if event.ID <= w.last {
		return len(raw), nil
	}
	n, err := w.dst.Write(raw)
	if err == nil {
		w.count++
		w.last = event.ID
	}
	return n, err
}
