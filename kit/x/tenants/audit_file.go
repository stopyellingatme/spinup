package tenants

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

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
	writer := &auditAppender{dst: gz, tenantID: id}
	old, err := os.Open(path)
	if err == nil {
		defer old.Close()
		reader, err := gzip.NewReader(old)
		if err != nil {
			return 0, "", err
		}
		defer reader.Close()
		writer.old = json.NewDecoder(reader)
		if err := writer.advance(); err != nil {
			return 0, "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, "", err
	}
	if _, err := audit.ExportTenant(ctx, q, id, writer); err != nil {
		return 0, "", err
	}
	for writer.raw != nil {
		if err := writer.copyOld(); err != nil {
			return 0, "", err
		}
	}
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
	return writer.count, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// auditAppender merges the archive and database streams in ID order.
// A restored sequence can reuse an ID. Only equal event content is a duplicate.
type auditAppender struct {
	dst            io.Writer
	old            *json.Decoder
	raw            json.RawMessage
	event          audit.Event
	tenantID, last int64
	count          int64
}

func (w *auditAppender) Write(raw []byte) (int, error) {
	var event audit.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return 0, err
	}
	duplicate := false
	for w.raw != nil && w.event.ID <= event.ID {
		if w.event.ID == event.ID {
			equal, err := equalAuditContent(w.raw, raw)
			if err != nil {
				return 0, err
			}
			duplicate = duplicate || equal
		}
		if err := w.copyOld(); err != nil {
			return 0, err
		}
	}
	if duplicate {
		return len(raw), nil
	}
	n, err := w.dst.Write(raw)
	if err == nil {
		w.count++
	}
	return n, err
}

func (w *auditAppender) advance() error {
	w.raw = nil
	if err := w.old.Decode(&w.raw); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return err
	}
	if err := json.Unmarshal(w.raw, &w.event); err != nil {
		return err
	}
	if w.event.TenantID != w.tenantID || w.event.ID <= 0 || w.event.ID < w.last {
		return errors.New("the audit file has an invalid event order or tenant")
	}
	w.last = w.event.ID
	return nil
}

func (w *auditAppender) copyOld() error {
	if _, err := w.dst.Write(append(w.raw, '\n')); err != nil {
		return err
	}
	w.count++
	return w.advance()
}

func equalAuditContent(a, b []byte) (bool, error) {
	var values [2]any
	for i, raw := range [][]byte{a, b} {
		dec := json.NewDecoder(bytes.NewReader(raw))
		// Preserve integer precision when comparing JSON numbers.
		dec.UseNumber()
		if err := dec.Decode(&values[i]); err != nil {
			return false, err
		}
	}
	return reflect.DeepEqual(values[0], values[1]), nil
}
