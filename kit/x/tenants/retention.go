package tenants

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/retention"
)

var auditNamePattern = regexp.MustCompile(`^tenant-[1-9][0-9]*\.jsonl\.gz$`)

// Retention adds the export, export artifact, and audit-file rules before the registry is scheduled.
// A zero TENANT_AUDIT_FILE_DAYS adds no audit-file rule.
func (s *Service) Retention(r *retention.Registry) {
	r.Add(retention.Rule{Name: "tenants.exports", Table: "tenant_exports", TimeColumn: "created_at", Period: time.Duration(s.exportDays) * 24 * time.Hour, Action: retention.Delete})
	r.Add(retention.Rule{Name: "tenants.export_artifacts", Period: time.Hour, Func: s.pruneExportArtifacts})
	if s.auditFileDays == 0 {
		return
	}
	r.Add(retention.Rule{Name: "tenants.audit_files", Period: time.Duration(s.auditFileDays) * 24 * time.Hour, Func: s.pruneAuditFiles})
}

func (s *Service) pruneAuditFiles(ctx context.Context, before time.Time, limit int) (int, error) {
	dir := filepath.Join(filepath.Dir(s.deleteList), "audit")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if count >= limit {
			break
		}
		if !entry.Type().IsRegular() || !auditNamePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return count, err
		}
		if info.ModTime().Before(before) {
			// Keep a file while step 7 can still need it after a failure.
			var id int64
			if _, err := fmt.Sscanf(entry.Name(), "tenant-%d.jsonl.gz", &id); err != nil {
				return count, err
			}
			pending, err := s.pendingRemoval(ctx, id)
			if err != nil {
				return count, err
			}
			if pending {
				continue
			}
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}
