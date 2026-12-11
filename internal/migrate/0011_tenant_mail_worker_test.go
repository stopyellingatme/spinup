package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

const mailWorkerPath = "api/cmd/worker/main.go"

func TestTenantMailWorkerRegistry(t *testing.T) {
	t.Parallel()
	var found []Migration
	for _, m := range All() {
		if m.ID == "0011_tenant_mail_worker" {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		t.Fatalf("registrations = %d", len(found))
	}
	m := found[0]
	if m.Stage != After || m.Since != TenantMailWorkerSince {
		t.Fatalf("migration = %+v", m)
	}
	for _, tc := range []struct {
		from, to string
		applied  []string
		want     bool
	}{
		{"0.0.0", TenantMailWorkerSince, nil, true},
		{TenantMailWorkerSince, TenantMailWorkerSince, nil, false},
		{"0.0.0", TenantMailWorkerSince, []string{m.ID}, false},
	} {
		pending, err := Pending(tc.from, tc.to, tc.applied, After)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(pending, func(p Migration) bool { return p.ID == m.ID }) != tc.want {
			t.Fatalf("pending = %+v", pending)
		}
	}
}

func TestTenantMailWorkerFixtures(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pristine", "edited"} {
		t.Run(name, func(t *testing.T) {
			before := readMailFixture(t, name, "before")
			after := readMailFixture(t, name, "after")
			testMailWorker(t, before, after, false)
			testMailWorker(t, after, after, false)
		})
	}
}

func TestTenantMailWorkerUnsupported(t *testing.T) {
	t.Parallel()
	source := readMailFixture(t, "pristine", "before")
	for _, tc := range []struct{ name, source string }{
		{"missing", ""},
		{"custom", "package main\nfunc main() {}\n"},
		{"syntax", source + "func broken(\n"},
		{"other method", strings.Replace(source, "mailers.Register(w)", "other.Register(w)", 1)},
		{"other constructor", strings.Replace(source, "mailapp.New(pool)", "custom.New(pool)", 1)},
		{"other worker", strings.Replace(source, "jobs.NewWorker(pool,", "custom.NewWorker(pool,", 1)},
		{"other pool", strings.Replace(source, "mailapp.New(pool)", "mailapp.New(otherPool)", 1)},
		{"nested", strings.Replace(source, "mailers.Register(w)", "if enabled { mailers.Register(w) }", 1)},
		{"duplicate", strings.Replace(source, "mailers.Register(w)", "mailers.Register(w)\n\tmailers.Register(w)", 1)},
		{"same line", strings.Replace(source, "mailers.Register(w)", "mailers.Register(w); appStart()", 1)},
		{"result", strings.Replace(source, "(*jobs.Worker, error)", "error", 1)},
		{"comment only", strings.Replace(source, "mailers.Register(w)", "// mailers.Register(w)", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) { testMailWorker(t, tc.source, tc.source, true) })
	}
}

func TestTenantMailWorkerSkipsPacks(t *testing.T) {
	t.Parallel()
	source := readMailFixture(t, "pristine", "before")
	for _, packs := range [][]string{nil, {"mail", "jobs"}, {"auth", "jobs"}, {"auth", "mail"}} {
		root := writeMailWorker(t, source)
		var out bytes.Buffer
		m := tenantMailWorker(&out)
		c := &Ctx{Root: root, Lock: &manifest.Lock{Packs: packs}}
		changes, err := m.Plan(c)
		if err != nil || len(changes) != 0 {
			t.Fatalf("plan = %+v, %v", changes, err)
		}
		for range 2 {
			if err := m.Apply(c); err != nil {
				t.Fatal(err)
			}
		}
		if out.Len() != 0 || readMailWorker(t, root) != source {
			t.Fatal("changed an excluded app")
		}
	}
	m := tenantMailWorker(&bytes.Buffer{})
	c := &Ctx{Root: t.TempDir()}
	if changes, err := m.Plan(c); err != nil || len(changes) != 0 {
		t.Fatalf("nil lock plan = %+v, %v", changes, err)
	}
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
}

func TestTenantMailWorkerLineEndings(t *testing.T) {
	t.Parallel()
	before := strings.ReplaceAll(readMailFixture(t, "pristine", "before"), "\n", "\r\n")
	after := strings.ReplaceAll(readMailFixture(t, "pristine", "after"), "\n", "\r\n")
	testMailWorker(t, before, after, false)
}

func testMailWorker(t *testing.T, before, after string, manual bool) {
	t.Helper()
	root := writeMailWorker(t, before)
	var out bytes.Buffer
	m := tenantMailWorker(&out)
	lock := &manifest.Lock{Packs: []string{"auth", "mail", "jobs"}}
	c := &Ctx{Root: root, Lock: lock, Answers: map[string]any{"keep": "value"}}
	changes, err := m.Plan(c)
	if err != nil {
		t.Fatal(err)
	}
	wantCount := 0
	if before != after || manual {
		wantCount = 1
	}
	if len(changes) != wantCount {
		t.Fatalf("plan = %+v", changes)
	}
	if wantCount != 0 && changes[0].Path != mailWorkerPath {
		t.Fatalf("path = %s", changes[0].Path)
	}
	if manual && (!strings.HasPrefix(changes[0].Desc, "Manual step:") || !strings.Contains(changes[0].Desc, "RegisterTenant") || !strings.Contains(changes[0].Desc, "docs/upgrade/tenant-mail.md")) {
		t.Fatalf("manual = %+v", changes)
	}
	if readMailWorker(t, root) != before || out.Len() != 0 {
		t.Fatal("Plan has side effects")
	}
	for range 2 {
		if err := m.Apply(c); err != nil {
			t.Fatal(err)
		}
		if got := readMailWorker(t, root); got != after {
			t.Fatalf("worker differs:\n%s\nwant:\n%s", got, after)
		}
		if after != "" {
			info, err := os.Stat(filepath.Join(root, mailWorkerPath))
			if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o640) {
				t.Fatalf("permissions: %v, %v", info, err)
			}
		}
	}
	if manual != (out.Len() != 0) {
		t.Fatalf("report = %q", out.String())
	}
	if !reflect.DeepEqual(c.Answers, map[string]any{"keep": "value"}) || !reflect.DeepEqual(lock.Packs, []string{"auth", "mail", "jobs"}) || len(lock.AppliedMigrations) != 0 {
		t.Fatal("changed migration context")
	}
	if !manual {
		if changes, err := m.Plan(c); err != nil || len(changes) != 0 {
			t.Fatalf("second plan = %+v, %v", changes, err)
		}
	}
}

func readMailFixture(t *testing.T, name, stage string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata/tenant_mail_worker", name, stage, mailWorkerPath))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeMailWorker(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	if source != "" {
		path := filepath.Join(root, mailWorkerPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func readMailWorker(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, mailWorkerPath))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
