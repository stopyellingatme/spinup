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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/retention"
)

func unpack(t *testing.T, raw []byte) ([]string, map[string][]byte) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	names := []string{}
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Format != tar.FormatUSTAR || h.Mode != 0644 || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || !h.ModTime.Equal(clockStart) {
			t.Fatalf("header: %+v", h)
		}
		names = append(names, h.Name)
		files[h.Name], err = io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
	}
	return names, files
}

func TestExportArchive(t *testing.T) {
	p, f := lifecycleDB(t)
	sqlExec(t, p, `CREATE TABLE export_sample(id bigint PRIMARY KEY, tenant_id bigint, label text, payload bytea, api_token_hash text, api_key text, apikey text, passwd text, credential text, client_secret text, private_note text);
 CREATE TABLE export_unkeyed(tenant_id bigint,label text);
 CREATE TABLE export_hidden(tenant_id bigint,label text)`)
	sqlExec(t, p, `INSERT INTO export_sample VALUES(2,$1,'second','byte-marker','token-marker','key-marker','apikey-marker','passwd-marker','credential-marker','secret-marker','note-marker'),(1,$1,'first',NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),(3,$2,'other-marker',NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`, f.TenantA, f.TenantB)
	sqlExec(t, p, `INSERT INTO export_unkeyed VALUES($1,'z'),($1,'a')`, f.TenantA)
	sqlExec(t, p, `INSERT INTO export_hidden VALUES($1,'hidden-marker')`, f.TenantA)
	s := service(t, p, ExcludeTable("export_hidden"), ExcludeColumns("export_sample", "private_note"))
	var a, b bytes.Buffer
	for _, w := range []*bytes.Buffer{&a, &b} {
		if err := s.writeArchive(t.Context(), f.TenantA, clockStart, w); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("archives differ")
	}
	names, files := unpack(t, a.Bytes())
	if !slices.Equal(names[:3], []string{"manifest.json", "tenant.json", "members.jsonl"}) || !slices.IsSorted(names[3:]) {
		t.Fatal(names)
	}
	for _, v := range []string{"byte-marker", "token-marker", "key-marker", "apikey-marker", "passwd-marker", "credential-marker", "secret-marker", "note-marker", "hidden-marker", "other-marker"} {
		for name, raw := range files {
			if bytes.Contains(raw, []byte(v)) {
				t.Fatalf("%s in %s", v, name)
			}
		}
	}
	want := fmt.Sprintf("{\"id\":1,\"tenant_id\":%d,\"label\":\"first\"}\n{\"id\":2,\"tenant_id\":%d,\"label\":\"second\"}\n", f.TenantA, f.TenantA)
	if string(files["tables/export_sample.jsonl"]) != want {
		t.Fatalf("rows: %s", files["tables/export_sample.jsonl"])
	}
	want = fmt.Sprintf("{\"tenant_id\":%d,\"label\":\"a\"}\n{\"tenant_id\":%d,\"label\":\"z\"}\n", f.TenantA, f.TenantA)
	if string(files["tables/export_unkeyed.jsonl"]) != want {
		t.Fatalf("unkeyed rows: %s", files["tables/export_unkeyed.jsonl"])
	}
	var manifest struct {
		Format   string
		Version  int
		TenantID int64 `json:"tenant_id"`
		Tables   []struct {
			Name   string
			Rows   int
			SHA256 string `json:"sha256"`
		}
		Omitted map[string][]string
	}
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Format != "spinup-tenant-export" || manifest.Version != 1 || manifest.TenantID != f.TenantA {
		t.Fatal(manifest)
	}
	for _, table := range manifest.Tables {
		raw := files["tables/"+table.Name+".jsonl"]
		if table.SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) || table.Rows != bytes.Count(raw, []byte{'\n'}) {
			t.Fatal(table)
		}
	}
	if !slices.Equal(manifest.Omitted["export_sample"], []string{"payload", "api_token_hash", "api_key", "apikey", "passwd", "credential", "client_secret", "private_note"}) {
		t.Fatal(manifest.Omitted)
	}
	if !bytes.Contains(files["members.jsonl"], []byte("admin-a@example.com")) {
		t.Fatal("missing member")
	}
}

func TestExportTablePolicy(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	root := "../../../internal/templates/packs"
	dirs, err := filepath.Glob(filepath.Join(root, "*", "files", "api", "db", "kit"))
	if err != nil {
		t.Fatal(err)
	}
	var packs []string
	for _, dir := range dirs {
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		pack, _, _ := strings.Cut(rel, string(filepath.Separator))
		packs = append(packs, pack)
	}
	p := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, packs...)))
	exported := []string{"memberships", "audit_events", "feature_flag_tenants", "billing_customers", "billing_subscriptions", "billing_entitlements", "billing_usage_reports", "billing_usage_keys", "billing_usage_totals", "connect_connections", "sms_numbers", "sms_consent", "sms_messages", "sms_number_orders", "llm_usage", "operator_entries"}
	rows, err := p.Query(t.Context(), `SELECT table_name FROM information_schema.columns WHERE table_schema='public' AND column_name='tenant_id' ORDER BY table_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !excludedExportTable(name) && !slices.Contains(exported, name) {
			t.Errorf("unclassified kit table: %s", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sessions", "api_keys", "api_key_usage", "connect_states", "webhook_events", "billing_checkout_sessions", "billing_hook_events", "live_outbox", "live_feeds", "llm_reservations", "tenant_exports", "tenant_export_parts", "tenant_removal_skips", "tenant_removals", "invitations", "mail_submissions"} {
		if !excludedExportTable(name) {
			t.Errorf("included %s", name)
		}
	}
	f := authtest.TwoTenants(t, p, auth.DefaultRoles())
	sqlExec(t, p, `UPDATE users SET email=replace(email,'example.test','example.com')`)
	s := service(t, p)
	var buf bytes.Buffer
	if err := s.writeArchive(t.Context(), f.TenantA, clockStart, &buf); err != nil {
		t.Fatal(err)
	}
	names, files := unpack(t, buf.Bytes())
	var manifest exportManifest
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	for _, table := range exported {
		if !slices.Contains(names, "tables/"+table+".jsonl") {
			t.Errorf("missing archive table: %s", table)
		}
		if !slices.ContainsFunc(manifest.Tables, func(item exportTable) bool { return item.Name == table }) {
			t.Errorf("missing manifest table: %s", table)
		}
	}
	for _, name := range names {
		table := strings.TrimSuffix(strings.TrimPrefix(name, "tables/"), ".jsonl")
		if excludedExportTable(table) {
			t.Fatal(name)
		}
	}
}

func TestExportRedactionPattern(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/adr/0025-audit-trail.md")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile("`" + `\(\?i\)\((password\|[^` + "`" + `]+)\)` + "`").FindSubmatch(raw)
	if len(pattern) != 2 {
		t.Fatal("audit pattern missing")
	}
	for _, word := range strings.Split(string(pattern[1]), "|") {
		if !strings.Contains(exportColumnPattern.String(), word) {
			t.Errorf("missing %s", word)
		}
	}
}

func TestExportRoutesJobAndRetention(t *testing.T) {
	p, f := lifecycleDB(t)
	t.Setenv("TENANT_EXPORT_DAYS", "2")
	t.Setenv("TENANT_AUDIT_FILE_DAYS", "0")
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
	h := lifecycleRoutes(t, p, s)
	admin := authtest.AsUser(h, f.AdminA)
	paths := []struct{ method, path string }{{"POST", "/api/tenant/exports"}, {"GET", "/api/tenant/exports"}, {"GET", "/api/tenant/exports/1/download"}}
	for _, v := range paths {
		for _, u := range []struct {
			h    http.Handler
			code int
		}{{h, 401}, {authtest.AsUser(h, f.MemberA), 403}} {
			if w := request(t, u.h, v.method, v.path, ""); w.Code != u.code {
				t.Fatalf("guard: %d %s", w.Code, w.Body)
			}
		}
		entry := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(auth.ContextWithEntry(auth.WithUser(r.Context(), f.AdminA), auth.Entry{ID: 1, TenantID: f.TenantA})))
		})
		if w := request(t, entry, v.method, v.path, ""); w.Code != 403 {
			t.Fatal(w.Code)
		}
		bearer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Authorization", "Bearer synthetic")
			admin.ServeHTTP(w, r)
		})
		if w := request(t, bearer, v.method, v.path, ""); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	sqlExec(t, p, `UPDATE tenants SET state='marked',delete_after=$2 WHERE id=$1`, f.TenantA, clockStart.Add(24*time.Hour))
	w := request(t, admin, "POST", "/api/tenant/exports", "")
	if w.Code != 202 {
		t.Fatalf("queue: %d %s", w.Code, w.Body)
	}
	var queued struct {
		ID    int64
		State string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	if queued.State != "queued" {
		t.Fatal(queued)
	}
	if w := request(t, admin, "POST", "/api/tenant/exports", ""); w.Code != 409 {
		t.Fatal(w.Code)
	}
	path := fmt.Sprintf("/api/tenant/exports/%d/download", queued.ID)
	if w := request(t, admin, "GET", path, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	job := number(t, p, `SELECT id FROM river_job WHERE kind='tenants.export' AND max_attempts=3 AND args->>'export_id'=$1`, fmt.Sprint(queued.ID))
	if (ExportArgs{}).Timeout() != 30*time.Minute {
		t.Fatal("timeout")
	}
	worker, err := jobs.NewWorker(p, jobs.WithPollInterval(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	s.Work(worker)
	if err := worker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Stop(t.Context()) })
	waitState(t, p, job, "completed")
	for range 2 {
		w = request(t, admin, "GET", path, "")
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/gzip" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Disposition") != fmt.Sprintf(`attachment; filename="tenant-%d-export-%d.tar.gz"`, f.TenantA, queued.ID) {
			t.Fatalf("download: %d %v %s", w.Code, w.Header(), w.Body)
		}
		unpack(t, w.Body.Bytes())
	}
	if w := request(t, authtest.AsUser(h, f.AdminB), "GET", path, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := request(t, admin, "GET", "/api/tenant/exports", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"expires_at":"2026-12-12T12:00:00Z"`) {
		t.Fatal(w.Body)
	}
	for action, count := range map[string]int{"tenant.export_requested": 1, "tenant.export_ready": 1, "tenant.export_downloaded": 2} {
		events, err := audit.List(t.Context(), p, audit.Filter{Action: action, TenantID: f.TenantA})
		if err != nil || len(events) != count {
			t.Fatalf("%s: %d %v", action, len(events), err)
		}
	}
	sqlExec(t, p, `UPDATE tenants SET state='removing',removing_at=$2 WHERE id=$1`, f.TenantA, clockStart)
	for _, v := range paths {
		if w := request(t, admin, v.method, v.path, ""); w.Code != 409 {
			t.Fatalf("removing %s: %d", v.path, w.Code)
		}
	}
	now := clockStart.Add(48 * time.Hour)
	reg := retention.New(p, retention.WithClock(func() time.Time { return now }))
	s.Retention(reg)
	if err := reg.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	counts, err := reg.Run(t.Context())
	if err != nil || counts["tenants.exports"] != 0 {
		t.Fatalf("retention boundary: %v %v", counts, err)
	}
	now = now.Add(time.Second)
	counts, err = reg.Run(t.Context())
	if err != nil || counts["tenants.exports"] != 1 {
		t.Fatalf("retention: %v %v", counts, err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, queued.ID) != 0 {
		t.Fatal("parts remain")
	}
}

func TestExportTooLargeAndCommand(t *testing.T) {
	p, f := lifecycleDB(t)
	t.Setenv("TENANT_EXPORT_MAX_BYTES", "1048576")
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
	sqlExec(t, p, `CREATE TABLE export_large(id bigint PRIMARY KEY,tenant_id bigint,value text)`)
	sqlExec(t, p, `INSERT INTO export_large SELECT g,$1,string_agg(md5((g*2000+j)::text),'') FROM generate_series(1,1000) g CROSS JOIN generate_series(1,100) j GROUP BY g`, f.TenantA)
	h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
	w := request(t, h, "POST", "/api/tenant/exports", "")
	if w.Code != 202 {
		t.Fatal(w.Body)
	}
	id := number(t, p, `SELECT id FROM tenant_exports WHERE tenant_id=$1`, f.TenantA)
	sqlExec(t, p, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES($1,0,'stale')`, id)
	if err := s.export(t.Context(), f.TenantA, id); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state='failed' AND error='too_large'`, id) != 1 || number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, id) != 0 {
		t.Fatal("size failure")
	}
	w = request(t, h, "GET", "/api/tenant/exports", "")
	if !strings.Contains(w.Body.String(), "The export is larger than the limit. Try: ask an operator to export with the app command.") {
		t.Fatal(w.Body)
	}
	events, err := audit.List(t.Context(), p, audit.Filter{Action: "tenant.export_failed", TenantID: f.TenantA})
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Changes), "too_large") {
		t.Fatalf("failure event: %v %v", events, err)
	}
	path := filepath.Join(t.TempDir(), "export.tar.gz")
	args := []string{"export", "--tenant", fmt.Sprint(f.TenantA), "--out", path, "--reason", "Synthetic export reason"}
	if err := s.runCommand(t.Context(), args, io.Discard); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 || info.Size() <= 1048576 {
		t.Fatalf("file: %v %v", info, err)
	}
	if err := s.runCommand(t.Context(), args, io.Discard); err == nil {
		t.Fatal("replaced file")
	}
	if number(t, p, `SELECT count(*) FROM tenant_exports`) != 1 {
		t.Fatal("command created row")
	}
	events, err = audit.List(t.Context(), p, audit.Filter{Action: "tenant.export_ready", TenantID: f.TenantA})
	if err != nil || len(events) != 1 || events[0].Actor.Kind != audit.KindOperator || !strings.Contains(string(events[0].Changes), "Synthetic export reason") {
		t.Fatalf("command event: %+v %v", events, err)
	}
	s.exportMaxBytes = 4 * 1048576
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
		t.Fatal(w.Body)
	}
	next := number(t, p, `SELECT max(id) FROM tenant_exports WHERE tenant_id=$1`, f.TenantA)
	if err := s.export(t.Context(), f.TenantA, next); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, next) < 2 {
		t.Fatal("missing archive parts")
	}
	w = request(t, h, "GET", fmt.Sprintf("/api/tenant/exports/%d/download", next), "")
	var size int64
	var digest string
	if err := p.QueryRow(t.Context(), `SELECT size,sha256 FROM tenant_exports WHERE id=$1`, next).Scan(&size, &digest); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || size != int64(w.Body.Len()) || digest != fmt.Sprintf("%x", sha256.Sum256(w.Body.Bytes())) {
		t.Fatal("archive parts differ")
	}
	unpack(t, w.Body.Bytes())
}

func TestExportFailureAndRetry(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit())
	h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 202 {
		t.Fatal(w.Body)
	}
	id := number(t, p, `SELECT id FROM tenant_exports WHERE tenant_id=$1`, f.TenantA)
	sqlExec(t, p, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES($1,0,'stale')`, id)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-marker"))
	err := s.export(t.Context(), f.TenantA, id)
	if err == nil || !strings.Contains(err.Error(), "Try:") || strings.Contains(err.Error(), "missing-marker") {
		t.Fatalf("public error: %v", err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state='failed' AND error='failed'`, id) != 1 || number(t, p, `SELECT count(*) FROM tenant_export_parts WHERE export_id=$1`, id) != 0 {
		t.Fatal("failure kept an open export or parts")
	}
	t.Setenv("TMPDIR", t.TempDir())
	if err := s.export(t.Context(), f.TenantA, id); err != nil {
		t.Fatal(err)
	}
	if err := s.export(t.Context(), f.TenantA, id); err != nil {
		t.Fatal(err)
	}
	if number(t, p, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state='ready'`, id) != 1 {
		t.Fatal("retry failed")
	}
	for _, action := range []string{"tenant.export_failed", "tenant.export_ready"} {
		events, err := audit.List(t.Context(), p, audit.Filter{Action: action, TenantID: f.TenantA})
		if err != nil || len(events) != 1 {
			t.Fatalf("%s: %d %v", action, len(events), err)
		}
	}
}

func TestExportSnapshot(t *testing.T) {
	p, f := lifecycleDB(t)
	sqlExec(t, p, `CREATE TABLE export_a(tenant_id bigint, value text); CREATE TABLE export_z(tenant_id bigint,value text)`)
	for _, table := range []string{"export_a", "export_z"} {
		sqlExec(t, p, `INSERT INTO `+table+` VALUES($1,'old')`, f.TenantA)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := lock.Exec(ctx, `LOCK TABLE export_z IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	s := service(t, p)
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- s.writeArchive(ctx, f.TenantA, clockStart, &buf) }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err := p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FROM "public"."export_z"%')`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the export did not reach the second table")
		case <-tick.C:
		}
	}
	for _, table := range []string{"export_a", "export_z"} {
		if _, err := lock.Exec(ctx, `UPDATE `+table+` SET value='new'`); err != nil {
			t.Fatal(err)
		}
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_, files := unpack(t, buf.Bytes())
	for _, table := range []string{"export_a", "export_z"} {
		if raw := files["tables/"+table+".jsonl"]; !bytes.Contains(raw, []byte(`"old"`)) || bytes.Contains(raw, []byte(`"new"`)) {
			t.Fatalf("snapshot %s: %s", table, raw)
		}
	}
}

func TestExportConcurrentRequests(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p)
	h := authtest.AsUser(lifecycleRoutes(t, p, s), f.AdminA)
	codes := make(chan int, 8)
	for range 8 {
		go func() { codes <- request(t, h, "POST", "/api/tenant/exports", "").Code }()
	}
	accepted := 0
	for range 8 {
		switch code := <-codes; code {
		case 202:
			accepted++
		case 409:
		default:
			t.Fatalf("concurrent status: %d", code)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted: %d", accepted)
	}
	sqlExec(t, p, `UPDATE tenant_exports SET state='running' WHERE tenant_id=$1`, f.TenantA)
	if w := request(t, h, "POST", "/api/tenant/exports", ""); w.Code != 409 {
		t.Fatalf("running: %d %s", w.Code, w.Body)
	}
}
