package tenants

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/retention"
)

func writeList(t *testing.T, path string, lines ...deletion) {
	t.Helper()
	var b bytes.Buffer
	for _, line := range lines {
		if err := json.NewEncoder(&b).Encode(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReplayPreservesAuditAfterSequenceRestore(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit())
	sqlExec(t, p, `UPDATE tenants SET created_at=$2 WHERE id=$1`, f.TenantA, clockStart.Add(-time.Hour))
	sqlExec(t, p, `SELECT setval(pg_get_serial_sequence('audit_events','id'),19,true)`)
	for _, action := range []string{"test.restored_first", "test.restored_second"} {
		if err := audit.Record(t.Context(), p, audit.Event{TenantID: f.TenantA, Action: action, Table: "tenants", RecordID: fmt.Sprint(f.TenantA), Changes: json.RawMessage(`{"value":"restored"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	current, err := audit.List(t.Context(), p, audit.Filter{TenantID: f.TenantA, Action: "test.restored_first"})
	if err != nil || len(current) != 1 {
		t.Fatalf("restored event: %v %v", current, err)
	}
	old := current[0]
	old.OccurredAt = old.OccurredAt.Add(-time.Hour)
	old.Changes = json.RawMessage(`{"value":"archived"}`)
	high := old
	high.ID = 100
	path := filepath.Join(filepath.Dir(s.deleteList), "audit", fmt.Sprintf("tenant-%d.jsonl.gz", f.TenantA))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	for _, event := range []audit.Event{old, high} {
		if err := json.NewEncoder(gz).Encode(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	writeList(t, s.deleteList, deletion{1, f.TenantA, clockStart})
	sqlExec(t, p, `CREATE FUNCTION fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='tenant.removed' THEN RAISE EXCEPTION 'synthetic failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_receipt BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION fail_receipt()`)
	if err := s.Replay(t.Context(), s.deleteList, io.Discard); err == nil {
		t.Fatal("receipt failure did not stop replay")
	}
	remaining, err := audit.List(t.Context(), p, audit.Filter{TenantID: f.TenantA})
	if err != nil || len(remaining) == 0 {
		t.Fatalf("events before prune: %v %v", remaining, err)
	}
	before, _ := auditFile(t, s, f.TenantA)
	want := append([]audit.Event{old, high}, remaining...)
	for _, event := range want {
		// The failure event is written after the archive, outside the failed transaction.
		if event.Action != "tenant.hook_failed" {
			assertAuditEvents(t, before, []audit.Event{event})
		}
	}
	sqlExec(t, p, `DROP TRIGGER fail_receipt ON audit_events`)
	if err := s.Replay(t.Context(), s.deleteList, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, _ := auditFile(t, s, f.TenantA)
	assertAuditEvents(t, after, want)
	if len(after) != len(want) {
		t.Fatal("retry duplicated archived events")
	}
	if number(t, p, `SELECT count(*) FROM audit_events WHERE tenant_id=$1`, f.TenantA) != 0 {
		t.Fatal("replay did not prune archived events")
	}
}

func assertAuditEvents(t *testing.T, got, want []audit.Event) {
	t.Helper()
	for _, event := range want {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, archived := range got {
			other, err := json.Marshal(archived)
			if err != nil {
				t.Fatal(err)
			}
			found = found || bytes.Equal(raw, other)
		}
		if !found {
			t.Fatalf("archive lost event: %s", raw)
		}
	}
}

func TestReplayRestoredActiveTenantAndSequence(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit())
	sqlExec(t, p, `UPDATE tenants SET created_at=$2 WHERE id=$1`, f.TenantA, clockStart.Add(-time.Hour))
	sqlExec(t, p, `CREATE TABLE test_duties(id bigint PRIMARY KEY,tenant_ref bigint REFERENCES tenants(id))`)
	sqlExec(t, p, `INSERT INTO test_duties VALUES (1,$1)`, f.TenantA)
	sqlExec(t, p, `CREATE TABLE api_keys(id bigint PRIMARY KEY,tenant_id bigint REFERENCES tenants ON DELETE CASCADE)`)
	sqlExec(t, p, `INSERT INTO api_keys VALUES (1,$1)`, f.TenantA)
	token := "synthetic-session-token"
	expiry := time.Now().Add(time.Hour)
	data, err := (scs.GobCodec{}).Encode(expiry, map[string]any{"auth.user_id": f.AdminA.ID, "auth.version": int64(1), "auth.tenant_id": f.TenantA})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(token))
	sqlExec(t, p, `INSERT INTO sessions(token,data,expiry,user_id,tenant_id) VALUES($1,$2,$3,$4,$5)`, base64.RawURLEncoding.EncodeToString(hash[:]), data, expiry, f.AdminA.ID, f.TenantA)
	a, err := auth.New(p)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Middleware()(auth.Required(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })))
	read := func() int {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/test", nil)
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := read(); got != 200 {
		t.Fatalf("before replay=%d", got)
	}
	// The backup holds running jobs: one of A, which the replay must remove, and one of B,
	// which it must keep.
	stale := `INSERT INTO river_job(kind,args,metadata,state,attempt,max_attempts,queue,priority,attempted_at) VALUES('test.stale','{}',jsonb_build_object('tenant_id',$1::bigint),'running',1,5,'default',1,now())`
	sqlExec(t, p, stale, f.TenantA)
	sqlExec(t, p, stale, f.TenantB)
	kept := testkit.SnapshotTenant(t, p, f.TenantB)
	s.AddHook(Hook{Name: "app.must_not_run", Run: func(context.Context, int64) error { t.Error("replay called a hook"); return nil }})
	maxID := f.TenantB + 1000
	writeList(t, s.deleteList, deletion{1, f.TenantA, clockStart}, deletion{1, maxID, clockStart})
	var out bytes.Buffer
	if err := s.Replay(t.Context(), s.deleteList, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "replayed 1 removals, 1 already gone, 0 skipped\n" {
		t.Fatal(out.String())
	}
	if got := read(); got != 401 {
		t.Fatalf("old cookie=%d", got)
	}
	testkit.AssertTenantRemoved(t, p, f.TenantA, kept)
	if got := number(t, p, `SELECT count(*) FROM river_job WHERE state='running' AND metadata @> jsonb_build_object('tenant_id',$1::bigint)`, f.TenantB); got != 1 {
		t.Fatalf("running jobs of B=%d", got)
	}
	events, _ := auditFile(t, s, f.TenantA)
	if len(events) == 0 {
		t.Fatal("missing restored audit data")
	}
	if next := number(t, p, `INSERT INTO tenants(name) VALUES('Synthetic next tenant') RETURNING id`); next <= maxID {
		t.Fatal("sequence did not advance")
	}
	before := number(t, p, `SELECT last_value FROM tenants_id_seq`)
	writeList(t, s.deleteList, deletion{1, 1, clockStart})
	if err := s.Replay(t.Context(), s.deleteList, &out); err != nil {
		t.Fatal(err)
	}
	if after := number(t, p, `SELECT last_value FROM tenants_id_seq`); after < before {
		t.Fatal("sequence decreased")
	}
}

func TestReplayBadLineMakesNoChangeAndReusedIDStays(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit())
	sqlExec(t, p, `UPDATE tenants SET created_at=$2 WHERE id=$1`, f.TenantA, clockStart.Add(-time.Hour))
	before := number(t, p, `SELECT last_value FROM tenants_id_seq`)
	writeList(t, s.deleteList, deletion{1, f.TenantA, clockStart}, deletion{1, before + 1000, clockStart})
	file, err := os.OpenFile(s.deleteList, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString("bad line\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := s.Replay(t.Context(), s.deleteList, &out); err == nil || !strings.Contains(err.Error(), "line 3") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("bad line: %v", err)
	}
	if number(t, p, `SELECT last_value FROM tenants_id_seq`) != before || number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='active'`, f.TenantA) != 1 {
		t.Fatal("bad replay changed database")
	}
	sqlExec(t, p, `UPDATE tenants SET created_at=$2 WHERE id=$1`, f.TenantA, clockStart.Add(time.Hour))
	writeList(t, s.deleteList, deletion{1, f.TenantA, clockStart})
	if err := s.Replay(t.Context(), s.deleteList, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "warning:") != 1 || !strings.Contains(out.String(), fmt.Sprint(f.TenantA)) || !strings.Contains(out.String(), "0 removals, 0 already gone, 1 skipped") {
		t.Fatal(out.String())
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='active'`, f.TenantA) != 1 {
		t.Fatal("reused ID removed")
	}
}

func TestCommandActions(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit())
	t.Setenv("SUDO_USER", "synthetic_login")
	s.AddHook(Hook{Name: "app.cleanup", Run: func(context.Context, int64) error { return nil }})
	id := fmt.Sprint(f.TenantA)
	reason := "Synthetic command reason"
	var out bytes.Buffer
	for _, args := range [][]string{
		{"status", "--tenant", id},
		{"mark", "--tenant", id, "--reason", reason},
		{"cancel", "--tenant", id, "--reason", reason},
		{"mark", "--tenant", id, "--reason", reason, "--now", "--i-know"},
	} {
		if err := s.runCommand(t.Context(), args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND delete_requested_by='command:synthetic_login'`, f.TenantA) != 1 {
		t.Fatal("command actor")
	}
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.runCommand(t.Context(), []string{"skip-hook", "--tenant", id, "--hook", "app.cleanup", "--reason", reason, "--i-know"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := s.runCommand(t.Context(), []string{"status", "--tenant", id}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "removing") {
		t.Fatal(out.String())
	}
	file := filepath.Join(t.TempDir(), "empty.jsonl")
	writeList(t, file)
	if err := s.runCommand(t.Context(), []string{"replay-deletions", "--file", file}, &out); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"other"}, {"status"}, {"mark", "--tenant", id, "--reason", reason, "--now"}, {"skip-hook", "--tenant", id, "--hook", "app.cleanup", "--reason", reason}, {"mark", "--tenant", id, "--reason", "short"}, {"status", "--tenant", "-1"}, {"status", "--tenant", id, "extra"}, {"replay-deletions"}, {"export", "--tenant", id, "--reason", reason}} {
		if err := s.runCommand(t.Context(), args, &out); err == nil || !strings.Contains(err.Error(), "Try:") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// M9c-7 supplies the archive writer. This test checks the command boundary.
	var called bool
	s.exportFile = func(_ context.Context, tenantID int64, path, why string) error {
		called = tenantID == f.TenantA && path == "synthetic.tar.gz" && why == reason
		return nil
	}
	if err := s.runCommand(t.Context(), []string{"export", "--tenant", id, "--out", "synthetic.tar.gz", "--reason", reason}, &out); err != nil || !called {
		t.Fatalf("export dispatch: %v", err)
	}
}

func TestAuditFileRetention(t *testing.T) {
	p, _ := lifecycleDB(t)
	s := service(t, p)
	dir := filepath.Join(filepath.Dir(s.deleteList), "audit")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tenant-1.jsonl.gz", "tenant-2.jsonl.gz", "keep.txt"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, clockStart.Add(-400*24*time.Hour), clockStart.Add(-400*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	r := retention.New(p, retention.WithClock(func() time.Time { return clockStart }))
	s.Retention(r)
	counts, err := r.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if counts["tenants.audit_files"] != 2 {
		t.Fatal(counts)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TENANT_AUDIT_FILE_DAYS", "0")
	s = service(t, p)
	r = retention.New(p)
	s.Retention(r)
	counts, err = r.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := counts["tenants.audit_files"]; ok {
		t.Fatal("zero days added a rule")
	}
}

func TestReplayLockedTenantHasPublicError(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p)
	sqlExec(t, p, `UPDATE tenants SET created_at=$2 WHERE id=$1`, f.TenantA, clockStart.Add(-time.Hour))
	writeList(t, s.deleteList, deletion{1, f.TenantA, clockStart})
	conn, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(hashtextextended('tenants.remove:' || $1::text,0))`, fmt.Sprint(f.TenantA)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended('tenants.remove:' || $1::text,0))`, fmt.Sprint(f.TenantA))
	}()
	err = s.Replay(t.Context(), s.deleteList, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Try:") || !strings.Contains(err.Error(), "another removal") {
		t.Fatalf("locked replay: %v", err)
	}
	if number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='active'`, f.TenantA) != 1 {
		t.Fatal("locked replay changed the tenant")
	}
}
