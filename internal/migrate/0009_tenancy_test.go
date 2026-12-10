package migrate_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/db/lint"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/migrate/migratetest"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// The frozen app of ADR 0043 section 15.12. The corpus holds the files that the generators
// of commit c1632d14 wrote. The base holds the other files of that app that the codemod
// reads. The after overlay holds the files that spinup g resource of this branch writes for
// the same commands (see testdata/tenancy/README.txt).
const (
	tenancyBase   = "testdata/tenancy/base"
	tenancyCorpus = "../../testdata/corpus/tenancy/old"
	tenancyAfter  = "testdata/tenancy/after"
	tenancySQL    = "testdata/tenancy/sql"
)

// The edits of the edited-file case: one statement of the notes queries and one function of
// the projects handler.
var tenancyEdits = map[string][2]string{
	"api/db/queries/notes.sql":          {"ORDER BY id\nLIMIT", "ORDER BY id DESC\nLIMIT"},
	"api/internal/handlers/projects.go": {"\treturn gen.DeleteProject204Response{}, nil", "\t// The owner changed this function.\n\treturn gen.DeleteProject204Response{}, nil"},
}

// tenancyList returns the resource list of the frozen app with the scopes of the move.
func tenancyList(confirmed bool, extra ...tenancy.Table) string {
	list := tenancy.List{Schema: 1, Confirmed: confirmed, Tables: []tenancy.Table{
		{Name: "announcements", Scope: tenancy.ScopeShared, Reason: "generated with --shared", Generated: true},
		{Name: "notes", Scope: tenancy.ScopeTenant, Generated: true},
		{Name: "projects", Scope: tenancy.ScopeTenant, Generated: true},
	}}
	for _, t := range extra {
		list.Put(t)
	}
	return string(list.Marshal())
}

// tenancyLock returns the lock of the frozen app.
func tenancyLock(t *testing.T) *manifest.Lock {
	t.Helper()
	lock, err := manifest.Load(filepath.Join(tenancyCorpus, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

// tenancyApp writes the frozen app to dir: the base, the lock and the api/ files of the
// corpus, then files. A file with the value "-" is removed.
func tenancyApp(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	copyTenancyDir(t, tenancyBase, dir, nil)
	copyTenancyDir(t, tenancyCorpus, dir, func(p string) bool { return p == "spinup.lock" || strings.HasPrefix(p, "api/") })
	writeTenancyFiles(t, dir, files)
}

func copyTenancyDir(t *testing.T, source, target string, keep func(string) bool) {
	t.Helper()
	err := filepath.WalkDir(source, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "README.txt" || keep != nil && !keep(rel) {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeTenancyFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if data == "-" {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readTenancyFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// editTenancy returns the files of the frozen app with the edits of tenancyEdits.
func editTenancy(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for name, edit := range tenancyEdits {
		text := readTenancyFile(t, tenancyCorpus+"/"+name)
		if strings.Count(text, edit[0]) != 1 {
			t.Fatalf("%s has %d copies of %q, want 1", name, strings.Count(text, edit[0]), edit[0])
		}
		files[name] = strings.Replace(text, edit[0], edit[1], 1)
	}
	return files
}

// tenancyPlan runs Plan on the app in root and checks that Plan changes no file.
func tenancyPlan(t *testing.T, root string, lock *manifest.Lock) ([]migrate.Change, error) {
	t.Helper()
	before := snapshot(t, root)
	changes, err := tenancyMigration(t).Plan(&migrate.Ctx{Root: root, From: "0.0.0", To: migrate.TenancySince, Answers: map[string]any{}, Lock: lock})
	if after := snapshot(t, root); !mapsEqual(before, after) {
		t.Fatal("Plan changed the app")
	}
	return changes, err
}

func tenancyMigration(t *testing.T) migrate.Migration {
	t.Helper()
	return kitMigration(t, migrate.TenancyID)
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestTenancyRegistered(t *testing.T) {
	t.Parallel()
	m := tenancyMigration(t)
	if m.Since != migrate.TenancySince || m.Stage != migrate.Before || migrate.TenancySince != "0.1.0-alpha.1300" {
		t.Fatalf("migration = %s, Since %q, Stage %d", m.ID, m.Since, m.Stage)
	}
	pending, err := migrate.Pending("0.1.0-alpha.1299", migrate.TenancySince, nil, migrate.Before)
	if err != nil || !slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.ID == migrate.TenancyID }) {
		t.Fatalf("%s is not pending up to %s: %v, %v", migrate.TenancyID, migrate.TenancySince, pending, err)
	}
	pending, err = migrate.Pending(migrate.TenancySince, migrate.TenancySince, nil, migrate.Before)
	if err != nil || slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.ID == migrate.TenancyID }) {
		t.Fatalf("%s is pending from %s: %v, %v", migrate.TenancyID, migrate.TenancySince, pending, err)
	}
}

// The errors of ADR 0043 section 15.3, with a line break before the Try: line.
const (
	tenancyNoList       = "cannot move the app to tenants: spinup.resources.toml is missing. Try: run spinup g tenancy, check the scope of each table, set confirmed = true, commit the file, then run spinup upgrade again."
	tenancyNotConfirmed = "cannot move the app to tenants: the resource list is not confirmed. Try: check the scope of each table in spinup.resources.toml, set confirmed = true, commit the file, then run spinup upgrade again."
	tenancyNoEntry      = "cannot move the app to tenants: the resource list has no entry for the table announcements. Try: run spinup g tenancy, check the new entry, commit the file, then run spinup upgrade again."
	tenancyNoUser       = "cannot move the table announcements to tenants: it has no user_id column that gives the tenant of a row. Try: set its scope to manual in spinup.resources.toml, commit the file, and move the table by hand (docs/upgrade/tenancy.md)."
)

func TestTenancyListErrors(t *testing.T) {
	t.Parallel()
	partial := tenancy.List{Schema: 1, Confirmed: true, Tables: []tenancy.Table{
		{Name: "notes", Scope: tenancy.ScopeTenant, Generated: true},
		{Name: "projects", Scope: tenancy.ScopeTenant, Generated: true},
	}}
	noUser := tenancy.List{Schema: 1, Confirmed: true, Tables: append(slices.Clone(partial.Tables), tenancy.Table{Name: "announcements", Scope: tenancy.ScopeTenant, Generated: true})}
	for _, tc := range []struct {
		name, list, want string
	}{
		{"no list", "", tenancyNoList},
		{"not confirmed", tenancyList(false), tenancyNotConfirmed},
		{"missing table", string(partial.Marshal()), tenancyNoEntry},
		{"no user_id", string(noUser.Marshal()), tenancyNoUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			files := map[string]string{}
			if tc.list != "" {
				files[tenancy.ListPath] = tc.list
			}
			tenancyApp(t, root, files)
			changes, err := tenancyPlan(t, root, tenancyLock(t))
			if err == nil || strings.ReplaceAll(err.Error(), "\n", " ") != tc.want || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("Plan error = %v, want %q with a Try: line", err, tc.want)
			}
			if len(changes) != 0 {
				t.Fatalf("Plan changes = %v, want none", changes)
			}
			before := snapshot(t, root)
			if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err == nil || strings.ReplaceAll(err.Error(), "\n", " ") != tc.want {
				t.Fatalf("Apply error = %v, want %q", err, tc.want)
			}
			if !mapsEqual(before, snapshot(t, root)) {
				t.Fatal("a failed Apply changed the app")
			}
		})
	}
}

// tenantTable is an app table in the tenant form of ADR 0043 section 5.2.
const tenantTable = `-- +goose Up
CREATE TABLE tasks (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL
);
CREATE UNIQUE INDEX tasks_tenant_id_id_idx ON tasks (tenant_id, id);

-- +goose Down
DROP TABLE tasks;
`

func TestTenancyNothingToDo(t *testing.T) {
	t.Parallel()
	noAuth := tenancyLock(t)
	noAuth.Packs = slices.DeleteFunc(slices.Clone(noAuth.Packs), func(p string) bool { return p == "auth" })
	for _, tc := range []struct {
		name  string
		lock  *manifest.Lock
		build func(t *testing.T, dir string)
	}{
		{"no auth module", noAuth, func(t *testing.T, dir string) { tenancyApp(t, dir, nil) }},
		{"no app table", tenancyLock(t), func(t *testing.T, dir string) { copyTenancyDir(t, tenancyBase, dir, nil) }},
		{"tenant tables only", tenancyLock(t), func(t *testing.T, dir string) {
			copyTenancyDir(t, tenancyBase, dir, nil)
			writeTenancyFiles(t, dir, map[string]string{"api/db/migrations/00012_create_tasks.sql": tenantTable})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.build(t, dir)
			changes, err := tenancyMigration(t).Plan(&migrate.Ctx{Root: dir, Answers: map[string]any{}, Lock: tc.lock})
			if err != nil || len(changes) != 0 {
				t.Fatalf("Plan = %v, %v, want no change and no error", changes, err)
			}
			migratetest.Run(t, tenancyMigration(t), dir, dir, migratetest.WithLock(tc.lock))
		})
	}
}

// tenancyCase builds the before and after trees of one case. The after tree is the before
// tree with the files of the after overlay, the migration of sql/<name>.sql, and then files.
func tenancyCase(t *testing.T, before map[string]string, sql string, after map[string]string) (string, string) {
	t.Helper()
	b, a := t.TempDir(), t.TempDir()
	tenancyApp(t, b, before)
	tenancyApp(t, a, before)
	copyTenancyDir(t, tenancyAfter, a, nil)
	if sql != "" {
		writeTenancyFiles(t, a, map[string]string{"api/db/migrations/00019_tenancy.sql": readTenancyFile(t, tenancySQL+"/"+sql+".sql")})
	}
	writeTenancyFiles(t, a, after)
	return b, a
}

func TestTenancyMove(t *testing.T) {
	t.Parallel()
	before, after := tenancyCase(t, map[string]string{tenancy.ListPath: tenancyList(true)}, "confirmed", nil)
	migratetest.Run(t, tenancyMigration(t), before, after, migratetest.WithLock(tenancyLock(t)))

	// The migration of ADR 0043 section 15.5.
	sql := readTenancyFile(t, after+"/api/db/migrations/00019_tenancy.sql")
	up, down, ok := strings.Cut(sql, "-- +goose Down\n")
	if !ok {
		t.Fatal("the migration has no Down part")
	}
	statements := func(text string) []string {
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
				out = append(out, line)
			}
		}
		return out
	}
	got := statements(up)
	if got[0] != `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);` {
		t.Fatalf("the first statement is %q, want the audit actor", got[0])
	}
	var want []string
	for _, table := range []string{"notes", "projects"} {
		want = append(want,
			"ALTER TABLE "+table+" DISABLE TRIGGER USER;",
			"ALTER TABLE "+table+" ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;",
			"UPDATE "+table+" AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;",
			"ALTER TABLE "+table+" ALTER COLUMN tenant_id SET NOT NULL;",
			"CREATE UNIQUE INDEX "+table+"_tenant_id_id_idx ON "+table+" (tenant_id, id);",
			"CREATE INDEX "+table+"_user_id_idx ON "+table+" (user_id);",
			"ALTER TABLE "+table+" ENABLE TRIGGER USER;")
	}
	want = append(want,
		"ALTER TABLE notes DROP CONSTRAINT notes_project_id_fkey;",
		"ALTER TABLE notes ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id);",
		"DROP INDEX notes_user_id_id_idx;",
		"DROP INDEX projects_user_id_id_idx;")
	if !slices.Equal(got[1:], want) {
		t.Fatalf("the Up statements are\n%s\nwant\n%s", strings.Join(got[1:], "\n"), strings.Join(want, "\n"))
	}
	// The Down part starts with the guard, then restores the old keys and columns.
	guard := statements(down)
	if !strings.HasPrefix(guard[1], "-- +goose StatementBegin") && guard[1] != "DO $$" {
		t.Fatalf("the Down part starts with %q, want the guard", guard[1])
	}
	for _, table := range []string{"notes", "projects"} {
		if !strings.Contains(down, "RAISE EXCEPTION 'cannot move "+table+" back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';") {
			t.Fatalf("the Down part has no guard for %s", table)
		}
		for _, line := range []string{"CREATE UNIQUE INDEX " + table + "_user_id_id_idx ON " + table + " (user_id, id);", "ALTER TABLE " + table + " DROP COLUMN tenant_id;"} {
			if !strings.Contains(down, line) {
				t.Fatalf("the Down part has no line %q", line)
			}
		}
	}
	if !strings.Contains(down, "ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, user_id) REFERENCES projects (id, user_id);") {
		t.Fatal("the Down part does not restore the reference of notes")
	}
	// spinup db lint accepts the migration.
	findings, err := lint.LintDirs(filepath.Join(after, "api/db/kit"), filepath.Join(after, "api/db/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.File == "00019_tenancy.sql" {
			t.Errorf("lint: %s:%d: %s: %s", f.File, f.Line, f.Rule, f.Message)
		}
	}
}

func TestTenancyMigrationNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"kit migrations up to 00018", map[string]string{"api/db/kit/00018_invitations.sql": "-- +goose Up\n"}, "00019_tenancy.sql"},
		{"app migration 00021", map[string]string{"api/db/migrations/00021_extra.sql": "-- +goose Up\nSELECT 1;\n"}, "00022_tenancy.sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			tc.files[tenancy.ListPath] = tenancyList(true)
			tenancyApp(t, root, tc.files)
			changes, err := tenancyPlan(t, root, tenancyLock(t))
			if err != nil || len(changes) == 0 || changes[0].Path != "api/db/migrations/"+tc.want {
				t.Fatalf("Plan = %v, %v, want the migration %s first", changes, err, tc.want)
			}
			if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err != nil {
				t.Fatal(err)
			}
			matches, err := filepath.Glob(filepath.Join(root, "api/db/migrations/*_tenancy.sql"))
			if err != nil || len(matches) != 1 || filepath.Base(matches[0]) != tc.want {
				t.Fatalf("migrations = %v, %v, want %s", matches, err, tc.want)
			}
		})
	}
}

func TestTenancyEditedFiles(t *testing.T) {
	t.Parallel()
	edits := editTenancy(t)
	files := map[string]string{tenancy.ListPath: tenancyList(true)}
	for name, data := range edits {
		files[name] = data
	}
	// The after tree keeps both edited files as they are.
	before, after := tenancyCase(t, files, "confirmed", edits)
	migratetest.Run(t, tenancyMigration(t), before, after, migratetest.WithLock(tenancyLock(t)))

	changes, err := tenancyPlan(t, before, tenancyLock(t))
	if err != nil {
		t.Fatal(err)
	}
	var manual []string
	for _, c := range changes {
		if strings.HasPrefix(c.Desc, "Manual step: ") {
			manual = append(manual, c.Path)
		}
	}
	if want := []string{"api/db/queries/notes.sql", "api/internal/handlers/projects.go"}; !slices.Equal(manual, want) {
		t.Fatalf("manual steps = %v, want %v", manual, want)
	}
}

// TestTenancyUnreadable checks a resource that resource.ExistingFiles cannot read back:
// each of its files stays, and the plan names each one as a manual step.
func TestTenancyUnreadable(t *testing.T) {
	t.Parallel()
	files := map[string]string{tenancy.ListPath: tenancyList(true), "api/openapi/schemas/project.yaml": "ProjectInput:\n  type: object\n"}
	kept := []string{"api/db/queries/projects.sql", "api/internal/handlers/projects.go", "api/internal/handlers/projects_history.go", "api/internal/handlers/projects_test.go", "api/openapi/paths/projects.yaml", "api/openapi/paths/projects_history.yaml"}
	after := map[string]string{"api/openapi/schemas/project.yaml": files["api/openapi/schemas/project.yaml"]}
	for _, name := range kept {
		after[name] = readTenancyFile(t, tenancyCorpus+"/"+name)
	}
	before, want := tenancyCase(t, files, "confirmed", after)
	migratetest.Run(t, tenancyMigration(t), before, want, migratetest.WithLock(tenancyLock(t)))
	changes, err := tenancyPlan(t, before, tenancyLock(t))
	if err != nil {
		t.Fatal(err)
	}
	var manual []string
	for _, c := range changes {
		if strings.HasPrefix(c.Desc, "Manual step: ") {
			manual = append(manual, c.Path)
		}
	}
	if !slices.Equal(manual, sortedWith(kept, "api/openapi/schemas/project.yaml")) {
		t.Fatalf("manual steps = %v, want each file of projects", manual)
	}
}

func sortedWith(paths []string, extra string) []string {
	out := append(slices.Clone(paths), extra)
	slices.Sort(out)
	return out
}

// importsOld is a handwritten table in the form before the move.
const importsOld = `-- +goose Up
CREATE TABLE imports (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source text NOT NULL
);
CREATE UNIQUE INDEX imports_user_id_id_idx ON imports (user_id, id);

-- +goose Down
DROP TABLE imports;
`

func TestTenancyHandwrittenTable(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		tenancy.ListPath: tenancyList(true, tenancy.Table{Name: "imports", Scope: tenancy.ScopeTenant}),
		"api/db/migrations/00015_create_imports.sql": importsOld,
	}
	before, after := tenancyCase(t, files, "handwritten", nil)
	migratetest.Run(t, tenancyMigration(t), before, after, migratetest.WithLock(tenancyLock(t)))
}

func TestTenancyManualTable(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		tenancy.ListPath: tenancyList(true, tenancy.Table{Name: "imports", Scope: tenancy.ScopeManual, Reason: "moved by hand"}),
		"api/db/migrations/00015_create_imports.sql": importsOld,
	}
	before, after := tenancyCase(t, files, "confirmed", nil)
	migratetest.Run(t, tenancyMigration(t), before, after, migratetest.WithLock(tenancyLock(t)))
	changes, err := tenancyPlan(t, before, tenancyLock(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(changes, func(c migrate.Change) bool {
		return c.Path == tenancy.ListPath && strings.HasPrefix(c.Desc, "Manual step: ") && strings.Contains(c.Desc, "imports")
	}) {
		t.Fatalf("Plan = %v, want a manual step for imports", changes)
	}
}

// TestTenancyPlanApply checks that Apply writes only paths that Plan names, and that each
// other path of a Plan change that is not a manual step keeps its bytes. Plan cannot render a
// file of a tenant table before the migration exists, so it names each file that it can
// replace. The tenant form of the path files of notes and projects has the old bytes.
func TestTenancyPlanApply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files func(t *testing.T) map[string]string
	}{
		{"confirmed", func(*testing.T) map[string]string { return nil }},
		{"edited", editTenancy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			files := map[string]string{tenancy.ListPath: tenancyList(true)}
			for name, data := range tc.files(t) {
				files[name] = data
			}
			tenancyApp(t, root, files)
			changes, err := tenancyPlan(t, root, tenancyLock(t))
			if err != nil {
				t.Fatal(err)
			}
			var planned []string
			for _, c := range changes {
				if !strings.HasPrefix(c.Desc, "Manual step: ") {
					planned = append(planned, filepath.Join(root, filepath.FromSlash(c.Path)))
				}
			}
			slices.Sort(planned)
			before := snapshot(t, root)
			if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err != nil {
				t.Fatal(err)
			}
			var written []string
			for p, data := range snapshot(t, root) {
				if old, ok := before[p]; !ok || !bytes.Equal([]byte(old), []byte(data)) {
					written = append(written, p)
				}
			}
			slices.Sort(written)
			var same []string
			for _, p := range planned {
				if !slices.Contains(written, p) {
					same = append(same, filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator))))
				}
			}
			want := []string{"api/openapi/paths/notes.yaml", "api/openapi/paths/projects.yaml"}
			if !slices.Equal(same, want) || len(planned)-len(same) != len(written) {
				t.Fatalf("Plan names\n%s\nApply writes\n%s", strings.Join(planned, "\n"), strings.Join(written, "\n"))
			}
		})
	}
}

// tenancyAuditSchema is the path of the audit event schema.
const tenancyAuditSchema = "api/openapi/schemas/audit_event.yaml"

// TestTenancyAuditSchema checks api/openapi/schemas/audit_event.yaml. The codemod writes the
// form with tenant_id over the file in the pristine old form: by the lock hash, or by the bytes
// of the old generator when the lock has no hash. It leaves a file that the owner changed and
// names it as a manual step. A file in the new form stays.
func TestTenancyAuditSchema(t *testing.T) {
	t.Parallel()
	old := readTenancyFile(t, tenancyCorpus+"/"+tenancyAuditSchema)
	current := readTenancyFile(t, tenancyAfter+"/"+tenancyAuditSchema)
	edited := strings.Replace(old, "    action:\n", "    # The owner changed this file.\n    action:\n", 1)
	noHash := tenancyLock(t)
	delete(noHash.Files, tenancyAuditSchema)
	for _, tc := range []struct {
		name, before, after string
		lock                *manifest.Lock
		manual              bool
	}{
		{"pristine by the lock hash", old, current, tenancyLock(t), false},
		{"pristine by the old bytes", old, current, noHash, false},
		{"new form", current, current, tenancyLock(t), false},
		{"edited by the owner", edited, edited, tenancyLock(t), true},
		{"edited, no lock entry", edited, edited, noHash, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{tenancy.ListPath: tenancyList(true), tenancyAuditSchema: tc.before}
			before, after := tenancyCase(t, files, "confirmed", map[string]string{tenancyAuditSchema: tc.after})
			migratetest.Run(t, tenancyMigration(t), before, after, migratetest.WithLock(tc.lock))
			changes, err := tenancyPlan(t, before, tc.lock)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(changes, func(c migrate.Change) bool { return c.Path == tenancyAuditSchema })
			switch {
			case tc.before == tc.after && !tc.manual:
				if i >= 0 {
					t.Fatalf("Plan names %s: %v, want no change", tenancyAuditSchema, changes[i])
				}
			case i < 0:
				t.Fatalf("Plan = %v, want a change for %s", changes, tenancyAuditSchema)
			case tc.manual != strings.HasPrefix(changes[i].Desc, "Manual step: "):
				t.Fatalf("the change of %s is %q, want manual %v", tenancyAuditSchema, changes[i].Desc, tc.manual)
			}
		})
	}
	// A moved app with the old schema file gets the new form too.
	moved := t.TempDir()
	tenancyApp(t, moved, map[string]string{tenancy.ListPath: tenancyList(true)})
	copyTenancyDir(t, tenancyAfter, moved, nil)
	writeTenancyFiles(t, moved, map[string]string{
		"api/db/migrations/00019_tenancy.sql": readTenancyFile(t, tenancySQL+"/confirmed.sql"),
		tenancyAuditSchema:                    old,
	})
	want := t.TempDir()
	copyTenancyDir(t, moved, want, nil)
	writeTenancyFiles(t, want, map[string]string{tenancyAuditSchema: current})
	migratetest.Run(t, tenancyMigration(t), moved, want, migratetest.WithLock(tenancyLock(t)))
}
