package migrate_test

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/migrate/migratetest"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// tenancyReportDir holds the spinup.toml of the report cases and the lines that each case
// prints.
const tenancyReportDir = "testdata/tenancy/report"

func TestTenancyReportRegistered(t *testing.T) {
	t.Parallel()
	m := kitMigration(t, migrate.TenancyReportID)
	if m.ID != "0010_tenancy_report" || m.Since != migrate.TenancySince || m.Stage != migrate.After {
		t.Fatalf("%s: Since %q, Stage %d, want %q and %d", m.ID, m.Since, m.Stage, migrate.TenancySince, migrate.After)
	}
	pending, err := migrate.Pending("0.0.1", migrate.TenancySince, nil, migrate.After)
	if err != nil || !slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.ID == migrate.TenancyReportID }) {
		t.Fatalf("%s is not pending up to %s: %v, %v", migrate.TenancyReportID, migrate.TenancySince, pending, err)
	}
}

// tenancyReportLines runs Plan two times and checks that both runs give the same lines. It
// then runs the codemod with migratetest: Apply writes no file and prints the same lines.
func tenancyReportLines(t *testing.T, root string, lock *manifest.Lock) []string {
	t.Helper()
	var lines [2][]string
	for i := range lines {
		changes, err := migrate.TenancyReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: lock})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		for _, c := range changes {
			if !strings.HasPrefix(c.Desc, "Manual step: ") {
				t.Fatalf("Plan gives a line that is not a manual step: %q", c.Desc)
			}
			lines[i] = append(lines[i], c.Desc)
		}
	}
	if !slices.Equal(lines[0], lines[1]) {
		t.Fatalf("two runs of Plan differ:\n%s\n---\n%s", strings.Join(lines[0], "\n"), strings.Join(lines[1], "\n"))
	}
	var out bytes.Buffer
	migratetest.Run(t, migrate.TenancyReportWith(&out), root, root, migratetest.WithLock(lock))
	// migratetest.Run applies the codemod two times.
	if want := slices.Concat(lines[0], lines[0]); !slices.Equal(nonEmptyLines(out.String()), want) {
		t.Fatalf("Apply printed:\n%s\nwant the lines of Plan two times:\n%s", out.String(), strings.Join(lines[0], "\n"))
	}
	return lines[0]
}

func wantTenancyReport(t *testing.T, name string) []string {
	t.Helper()
	return nonEmptyLines(readTenancyFile(t, filepath.Join(tenancyReportDir, name)))
}

func compareTenancyReport(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestTenancyReportEdited checks the app after the merge of the move: the tree that
// 0009_tenancy wrote for the frozen app with two edited files and a manual table.
func TestTenancyReportEdited(t *testing.T) {
	t.Parallel()
	edits := editTenancy(t)
	files := map[string]string{
		tenancy.ListPath: tenancyList(true, tenancy.Table{Name: "imports", Scope: tenancy.ScopeManual, Reason: "moved by hand"}),
		"api/db/migrations/00015_create_imports.sql": importsOld,
		"spinup.toml": readTenancyFile(t, tenancyReportDir+"/spinup.toml"),
	}
	for name, data := range edits {
		files[name] = data
	}
	_, after := tenancyCase(t, files, "confirmed", edits)
	compareTenancyReport(t, tenancyReportLines(t, after, tenancyLock(t)), wantTenancyReport(t, "edited.txt"))
}

// TestTenancyReportUnreadable checks a resource that resource.ExistingFiles cannot read
// back: each API file of the resource keeps the form before tenants.
func TestTenancyReportUnreadable(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		tenancy.ListPath:                   tenancyList(true),
		"api/openapi/schemas/project.yaml": "ProjectInput:\n  type: object\n",
		"spinup.toml":                      readTenancyFile(t, tenancyReportDir+"/spinup.toml"),
	}
	after := map[string]string{"api/openapi/schemas/project.yaml": files["api/openapi/schemas/project.yaml"]}
	for _, name := range []string{"api/db/queries/projects.sql", "api/internal/handlers/projects.go", "api/internal/handlers/projects_history.go", "api/internal/handlers/projects_test.go", "api/openapi/paths/projects.yaml", "api/openapi/paths/projects_history.yaml"} {
		after[name] = readTenancyFile(t, tenancyCorpus+"/"+name)
	}
	_, tree := tenancyCase(t, files, "confirmed", after)
	compareTenancyReport(t, tenancyReportLines(t, tree, tenancyLock(t)), wantTenancyReport(t, "unreadable.txt"))
}

// TestTenancyReportMoved checks the frozen app after a move with no edit: the stop, the
// operators with the default admin role, and the audit backfill. There is no billing line.
func TestTenancyReportMoved(t *testing.T) {
	t.Parallel()
	_, after := tenancyCase(t, map[string]string{tenancy.ListPath: tenancyList(true)}, "confirmed", nil)
	got := tenancyReportLines(t, after, tenancyLock(t))
	want := wantTenancyReport(t, "edited.txt")
	want = []string{want[0], strings.Replace(want[1], "role = 'owner'", "role = 'manager'", 1), want[5]}
	compareTenancyReport(t, got, want)
}

func TestTenancyReportModules(t *testing.T) {
	t.Parallel()
	edited := wantTenancyReport(t, "edited.txt")
	operators := strings.Replace(edited[1], "role = 'owner'", "role = 'manager'", 1)
	for _, tc := range []struct {
		name  string
		packs []string
		files map[string]string
		want  []string
	}{
		{"no auth module", []string{"base", "api", "web", "audit"}, map[string]string{"spinup.toml": "[app]\nname = \"x\"\n"}, nil},
		{"auth and no table", []string{"base", "api", "auth"}, map[string]string{"spinup.toml": "[app]\nname = \"x\"\n"}, []string{edited[0], operators}},
		{"audit", []string{"base", "api", "auth", "audit"}, map[string]string{"spinup.toml": "[app]\nname = \"x\"\n"}, []string{edited[0], operators, edited[5]}},
		{"billing", []string{"base", "api", "auth", "billing"}, map[string]string{"spinup.toml": readTenancyFile(t, tenancyReportDir+"/spinup.toml")}, []string{edited[0], edited[1], edited[6], edited[7]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeTree(t, tc.files)
			compareTenancyReport(t, tenancyReportLines(t, root, &manifest.Lock{Packs: tc.packs}), tc.want)
		})
	}
}

// TestTenancyReportNeverFails checks a tree that the codemod cannot read: Plan and Apply
// return no error, and the output holds one manual step that names the problem.
func TestTenancyReportNeverFails(t *testing.T) {
	t.Parallel()
	lock := &manifest.Lock{Packs: []string{"base", "api", "auth"}}
	for name, root := range map[string]string{
		"missing app":   filepath.Join(t.TempDir(), "missing"),
		"app is a file": writeTree(t, map[string]string{"app": "a file\n"}) + "/app",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changes, err := migrate.TenancyReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: root, Lock: lock})
			if err != nil || len(changes) != 1 || !strings.HasPrefix(changes[0].Desc, "Manual step: check each step of the tenancy move by hand: cannot read the app (") {
				t.Fatalf("Plan = %v, %v, want one manual step that names the problem", changes, err)
			}
			var out bytes.Buffer
			if err := migrate.TenancyReportWith(&out).Apply(&migrate.Ctx{Root: root, Lock: lock}); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if got := nonEmptyLines(out.String()); !slices.Equal(got, []string{changes[0].Desc}) {
				t.Fatalf("Apply printed %q, want %q", got, changes[0].Desc)
			}
		})
	}
	// A spinup.toml and a resource list that the codemod cannot parse become lines.
	root := writeTree(t, map[string]string{"spinup.toml": "[app\n", tenancy.ListPath: "tables = 3\n"})
	changes, err := migrate.TenancyReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: root, Lock: lock})
	if err != nil || len(changes) != 3 ||
		!strings.HasPrefix(changes[1].Desc, "Manual step: name the operators by hand: cannot read spinup.toml (") ||
		!strings.HasPrefix(changes[2].Desc, "Manual step: check the generated files and the manual tables by hand: cannot read spinup.resources.toml (") {
		t.Fatalf("Plan = %v, %v, want the stop and two lines that name the problems", changes, err)
	}
}
