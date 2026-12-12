package tenants

import (
	"archive/tar"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

var exportColumnPattern = regexp.MustCompile(`(?i)(password|passwd|secret|token|api_?key|hash|credential|digest|cipher|sealed|verifier)`)

const exportTempPrefix = "tenant-export-"

func exportTempPattern() string {
	return fmt.Sprintf("%s%d-*", exportTempPrefix, os.Getpid())
}

// pruneExportTemps removes old copies only after their process has ended.
func (s *Service) pruneExportTemps(ctx context.Context) error {
	for {
		n, err := s.pruneExportArtifacts(ctx, time.Time{}, 1000)
		if err != nil || n < 1000 {
			return err
		}
	}
}

// pruneExportArtifacts supplies bounded batches for retention.
func (s *Service) pruneExportArtifacts(ctx context.Context, _ time.Time, limit int) (int, error) {
	entries, err := os.ReadDir(os.TempDir())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	cut := s.now().Add(-(ExportArgs{}).Timeout())
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if count >= limit {
			break
		}
		owner, ok := strings.CutPrefix(entry.Name(), exportTempPrefix)
		if !ok || (!entry.IsDir() && !entry.Type().IsRegular()) {
			continue
		}
		owner, _, ok = strings.Cut(owner, "-")
		pid, err := strconv.Atoi(owner)
		if !ok || err != nil || pid <= 0 || pid == os.Getpid() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return count, err
		}
		if !info.ModTime().Before(cut) {
			continue
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		err = process.Signal(syscall.Signal(0))
		_ = process.Release()
		if !errors.Is(err, syscall.ESRCH) && !errors.Is(err, os.ErrProcessDone) {
			// An active or inaccessible process can still need the data.
			continue
		}
		if err := os.RemoveAll(filepath.Join(os.TempDir(), entry.Name())); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// ExcludeTable omits an app table from each export.
func ExcludeTable(name string) Option {
	return func(s *Service) {
		if s.exportTables == nil {
			s.exportTables = map[string]bool{}
		}
		s.exportTables[name] = true
	}
}

// ExcludeColumns omits columns of an app table from each export.
func ExcludeColumns(table string, columns ...string) Option {
	return func(s *Service) {
		if s.exportColumns == nil {
			s.exportColumns = map[string][]string{}
		}
		s.exportColumns[table] = append(s.exportColumns[table], columns...)
	}
}

func excludedExportTable(name string) bool {
	if strings.HasPrefix(name, "api_key_") {
		return true
	}
	switch name {
	case "sessions", "api_keys", "connect_states", "webhook_events", "billing_checkout_sessions", "billing_hook_events", "live_outbox", "live_feeds", "llm_reservations", "tenant_exports", "tenant_export_parts", "tenant_removal_skips", "tenant_removals", "invitations", "mail_submissions":
		return true
	}
	return false
}

type exportTable struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	SHA256 string `json:"sha256"`
}

type exportManifest struct {
	Format    string              `json:"format"`
	Version   int                 `json:"version"`
	TenantID  int64               `json:"tenant_id"`
	CreatedAt time.Time           `json:"created_at"`
	Tables    []exportTable       `json:"tables"`
	Omitted   map[string][]string `json:"omitted"`
}

type archiveEntry struct {
	name, path string
	size       int64
}

type exportBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// writeArchive reads all data through one snapshot. Temporary files bound memory use.
func (s *Service) writeArchive(ctx context.Context, id int64, at time.Time, dst io.Writer) error {
	return s.writeArchiveWith(ctx, s.pool, id, at, dst)
}

func (s *Service) writeArchiveWith(ctx context.Context, db exportBeginner, id int64, at time.Time, dst io.Writer) error {
	if err := s.pruneExportTemps(ctx); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", exportTempPattern())
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	manifest := exportManifest{Format: "spinup-tenant-export", Version: 1, TenantID: id, CreatedAt: at.UTC(), Tables: []exportTable{}, Omitted: map[string][]string{}}
	entries := []archiveEntry{}
	queries := []struct{ name, sql string }{
		{"tenant.json", `SELECT row_to_json(r) FROM (SELECT id,name,state,created_at FROM public.tenants WHERE id=$1 AND state IN ('active','marked')) r`},
		{"members.jsonl", `SELECT row_to_json(r) FROM (SELECT u.email,m.role,m.created_at FROM public.memberships m JOIN public.users u ON u.id=m.user_id WHERE m.tenant_id=$1 ORDER BY m.user_id) r`},
	}
	for _, q := range queries {
		entry, count, _, err := spoolExport(ctx, tx, dir, q.name, q.sql, id)
		if err != nil {
			return err
		}
		if q.name == "tenant.json" && count != 1 {
			return pgx.ErrNoRows
		}
		entries = append(entries, entry)
	}
	rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relkind IN ('r','p') AND NOT c.relispartition AND EXISTS (SELECT 1 FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid AND a.attname='tenant_id' AND a.attnum>0 AND NOT a.attisdropped) ORDER BY c.relname COLLATE "C"`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		if excludedExportTable(name) || s.exportTables[name] {
			continue
		}
		query, omitted, err := s.exportQuery(ctx, tx, name)
		if err != nil {
			return err
		}
		if len(omitted) > 0 {
			manifest.Omitted[name] = omitted
		}
		entry, count, digest, err := spoolExport(ctx, tx, dir, "tables/"+name+".jsonl", query, id)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
		manifest.Tables = append(manifest.Tables, exportTable{Name: name, Rows: count, SHA256: digest})
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	// The snapshot is complete before compression or storage starts.
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	gz := gzip.NewWriter(dst)
	tw := tar.NewWriter(gz)
	if err := writeExportHeader(tw, "manifest.json", int64(len(raw)+1), at); err != nil {
		return err
	}
	if _, err := tw.Write(append(raw, '\n')); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeExportHeader(tw, entry.name, entry.size, at); err != nil {
			return err
		}
		if err := copyExportEntry(tw, entry.path); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeExportHeader(tw *tar.Writer, name string, size int64, at time.Time) error {
	return tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: size, ModTime: at.UTC().Truncate(time.Second), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR})
}

func copyExportEntry(dst io.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(dst, f)
	return err
}

func spoolExport(ctx context.Context, q Querier, dir, name, query string, id int64) (archiveEntry, int64, string, error) {
	// Use an opaque path. Catalog names never become filesystem paths.
	f, err := os.CreateTemp(dir, "entry-*")
	if err != nil {
		return archiveEntry{}, 0, "", err
	}
	defer f.Close()
	hash := sha256.New()
	dst := io.MultiWriter(f, hash)
	rows, err := q.Query(ctx, query, id)
	if err != nil {
		return archiveEntry{}, 0, "", err
	}
	defer rows.Close()
	var count, size int64
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return archiveEntry{}, 0, "", err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return archiveEntry{}, 0, "", err
		}
		n, err := dst.Write(append(compact.Bytes(), '\n'))
		if err != nil {
			return archiveEntry{}, 0, "", err
		}
		size += int64(n)
		count++
	}
	if err := rows.Err(); err != nil {
		return archiveEntry{}, 0, "", err
	}
	return archiveEntry{name: name, path: f.Name(), size: size}, count, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (s *Service) exportQuery(ctx context.Context, q Querier, table string) (string, []string, error) {
	rows, err := q.Query(ctx, `SELECT a.attname,COALESCE(NULLIF(t.typbasetype,0),t.oid)='bytea'::regtype FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_type t ON t.oid=a.atttypid WHERE a.attrelid=$1::regclass AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, pgx.Identifier{"public", table}.Sanitize())
	if err != nil {
		return "", nil, err
	}
	var columns, omitted []string
	for rows.Next() {
		var name string
		var binary bool
		if err := rows.Scan(&name, &binary); err != nil {
			rows.Close()
			return "", nil, err
		}
		if binary || exportColumnPattern.MatchString(name) || slices.Contains(s.exportColumns[table], name) {
			omitted = append(omitted, name)
		} else {
			columns = append(columns, "t."+pgx.Identifier{name}.Sanitize())
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", nil, err
	}
	rows, err = q.Query(ctx, `SELECT a.attname FROM pg_catalog.pg_index i CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY k(attnum,pos) JOIN pg_catalog.pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum WHERE i.indrelid=$1::regclass AND i.indisprimary ORDER BY k.pos`, pgx.Identifier{"public", table}.Sanitize())
	if err != nil {
		return "", nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", nil, err
	}
	order := `row_to_json(t)::text COLLATE "C"`
	if len(keys) > 0 {
		for i, key := range keys {
			keys[i] = "t." + pgx.Identifier{key}.Sanitize()
		}
		order = strings.Join(keys, ",")
	}
	value := `'{}'::json`
	if len(columns) > 0 {
		value = `(SELECT row_to_json(r) FROM (SELECT ` + strings.Join(columns, ",") + `) r)`
	}
	return `SELECT ` + value + ` FROM ` + pgx.Identifier{"public", table}.Sanitize() + ` t WHERE t.tenant_id=$1 ORDER BY ` + order, omitted, nil
}
