package tenants

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/x/retention"
)

func TestExportDownloadExpiry(t *testing.T) {
	p, f := lifecycleDB(t)
	t.Setenv("TENANT_EXPORT_DAYS", "2")
	now := clockStart
	s := service(t, p, WithClock(func() time.Time { return now }))
	h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
	id := number(t, p, `INSERT INTO tenant_exports(tenant_id,requested_by,state,size,created_at) VALUES($1,'test','ready',4,$2) RETURNING id`, f.TenantA, clockStart)
	sqlExec(t, p, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES($1,0,'data')`, id)
	path := fmt.Sprintf("/api/tenant/exports/%d/download", id)
	for _, test := range []struct {
		at   time.Time
		code int
	}{{clockStart.Add(48*time.Hour - time.Nanosecond), 200}, {clockStart.Add(48 * time.Hour), 404}, {clockStart.Add(49 * time.Hour), 404}} {
		now = test.at
		for _, method := range []string{"GET", "HEAD"} {
			if w := request(t, h, method, path, ""); w.Code != test.code {
				t.Errorf("%s at %s: got %d, want %d", method, now, w.Code, test.code)
			}
		}
	}
	if number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, id) != 1 {
		t.Fatal("the test must precede retention")
	}
}

func TestExportCommandPublication(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(fmt.Sprint(collision), func(t *testing.T) {
			p, f := lifecycleDB(t)
			s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
			sqlExec(t, p, `CREATE TABLE export_block(tenant_id bigint)`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			lock, err := p.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := lock.Exec(ctx, `LOCK TABLE export_block IN ACCESS EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "export.tar.gz")
			done := make(chan error, 1)
			go func() {
				done <- s.runCommand(ctx, []string{"export", "--tenant", fmt.Sprint(f.TenantA), "--out", path, "--reason", "Synthetic reason"}, io.Discard)
			}()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				var blocked bool
				if err := p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FROM "public"."export_block"%')`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("the command did not reach the table")
				case <-tick.C:
				}
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Error("the final path exists before archive completion")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() == filepath.Base(path) {
				t.Error("the command did not create a temporary sibling")
			}
			if collision {
				if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := lock.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			if err := <-done; err == nil {
				t.Error("the command accepted a failed write or a path collision")
			}
			if collision {
				raw, err := os.ReadFile(path)
				if err != nil || string(raw) != "existing" {
					t.Errorf("replaced the existing file: %q %v", raw, err)
				}
			} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Error("the failed command left a final file")
			}
			entries, err = os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if collision {
				want = 1
			}
			if len(entries) != want {
				t.Errorf("temporary files remain: %v", entries)
			}
			if number(t, p, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='tenant.export_ready'`, f.TenantA) != 0 {
				t.Error("the failed publication recorded a ready event")
			}
		})
	}
}

func TestExportTerminalJobRecovery(t *testing.T) {
	for _, state := range []string{"queued", "running"} {
		for _, terminal := range []string{"discarded", "cancelled"} {
			t.Run(state+"_"+terminal, func(t *testing.T) {
				p, f := lifecycleDB(t)
				s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
				h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
				if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
					t.Fatal(w.Body)
				}
				id := number(t, p, `SELECT id FROM tenant_exports WHERE tenant_id=$1`, f.TenantA)
				sqlExec(t, p, `UPDATE tenant_exports SET state=$2 WHERE id=$1`, id, state)
				sqlExec(t, p, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES($1,0,'partial')`, id)
				sqlExec(t, p, `UPDATE river_job SET state=$2::river_job_state,finalized_at=$3 WHERE kind='tenants.export' AND args->>'export_id'=$1`, fmt.Sprint(id), terminal, clockStart)
				other := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminB)
				if w := request(t, other, "GET", "/api/tenant/exports", ""); w.Code != 200 {
					t.Fatal(w.Body)
				}
				if number(t, p, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state=$2`, id, state) != 1 {
					t.Fatal("another tenant reconciled the export")
				}
				if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
					t.Fatalf("replacement: %d %s", w.Code, w.Body)
				}
				if number(t, p, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state='failed' AND error='failed' AND size IS NULL AND sha256 IS NULL AND ready_at IS NULL`, id) != 1 {
					t.Error("the abandoned export remains open")
				}
				if number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, id) != 0 {
					t.Error("the abandoned parts remain")
				}
				if number(t, p, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='tenant.export_failed'`, f.TenantA) != 1 {
					t.Error("the failure event is missing")
				}
			})
		}
	}
}

func TestExportReconcileActiveWorker(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithClock(func() time.Time { return clockStart }))
	h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
		t.Fatal(w.Body)
	}
	id := number(t, p, `SELECT id FROM tenant_exports WHERE tenant_id=$1`, f.TenantA)
	sqlExec(t, p, `UPDATE river_job SET state='cancelled',finalized_at=$2 WHERE kind='tenants.export' AND args->>'export_id'=$1`, fmt.Sprint(id), clockStart)
	conn, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	const lock = `SELECT pg_advisory_lock(hashtextextended('tenants.export:' || $1::text,0))`
	const unlock = `SELECT pg_advisory_unlock(hashtextextended('tenants.export:' || $1::text,0))`
	if _, err := conn.Exec(t.Context(), lock, fmt.Sprint(id)); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), unlock, fmt.Sprint(id)) }()
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 409 {
		t.Fatalf("the active worker lost its export: %d %s", w.Code, w.Body)
	}
	if _, err := conn.Exec(t.Context(), unlock, fmt.Sprint(id)); err != nil {
		t.Fatal(err)
	}
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
		t.Fatalf("the ended worker still blocks an export: %d %s", w.Code, w.Body)
	}
}

func TestExportTemporaryCleanup(t *testing.T) {
	p, f := lifecycleDB(t)
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	s := service(t, p, WithClock(func() time.Time { return clockStart }))
	old := clockStart.Add(-31 * time.Minute)
	paths := []struct {
		name      string
		at        time.Time
		dir, keep bool
	}{
		{"tenant-export-2147483647-old-dir", old, true, false},
		{"tenant-export-2147483647-old-file", old, false, false},
		{"tenant-export-2147483647-new-dir", clockStart.Add(-time.Minute), true, true},
		{"tenant-export-2147483647-boundary", clockStart.Add(-30 * time.Minute), true, true},
		{fmt.Sprintf("tenant-export-%d-active-dir", os.Getpid()), old, true, true},
		{fmt.Sprintf("tenant-export-%d-active-file", os.Getpid()), old, false, true},
		{fmt.Sprintf("tenant-export-%d-other-process", os.Getppid()), old, true, true},
		{"unrelated", old, true, true},
	}
	for _, item := range paths {
		path := filepath.Join(dir, item.name)
		if item.dir {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "data"), []byte("synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, item.at, item.at); err != nil {
			t.Fatal(err)
		}
	}
	id := number(t, p, `INSERT INTO tenant_exports(tenant_id,requested_by,created_at) VALUES($1,'test',$2) RETURNING id`, f.TenantA, clockStart)
	if err := s.export(t.Context(), f.TenantA, id); err != nil {
		t.Fatal(err)
	}
	for _, item := range paths {
		_, err := os.Stat(filepath.Join(dir, item.name))
		if item.keep && err != nil {
			t.Errorf("removed protected artifact %s: %v", item.name, err)
		}
		if !item.keep && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("kept an abandoned artifact %s: %v", item.name, err)
		}
	}
	for i := range 3 {
		path := filepath.Join(dir, fmt.Sprintf("tenant-export-2147483647-retention-%d", i))
		if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.pruneExportArtifacts(t.Context(), clockStart, 1); err != nil || n != 1 {
		t.Fatalf("cleanup batch: %d %v", n, err)
	}
	r := retention.New(p, retention.WithClock(func() time.Time { return clockStart }))
	r.Add(retention.Rule{Name: "tenants.export_artifacts", Period: time.Hour, Func: s.pruneExportArtifacts})
	counts, err := r.Run(t.Context())
	if err != nil || counts["tenants.export_artifacts"] != 2 {
		t.Fatalf("retention cleanup: %v %v", counts, err)
	}
}
