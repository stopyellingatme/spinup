package resource

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// moduleApp writes a new app with the modules that the options of a resource need.
func moduleApp(t *testing.T) (string, []string) {
	t.Helper()
	packs := []string{"base", "api", "web", "auth", "audit", "live", "apikeys", "mcp"}
	return renderApp(t, packs, []string{"auth", "audit", "live", "apikeys", "mcp"}), packs
}

// generate runs spinup g resource in root and writes the plan.
func generate(t *testing.T, root string, packs []string, args ...string) *gen.Output {
	t.Helper()
	var names, flags []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			flags = append(flags, arg)
		} else {
			names = append(names, arg)
		}
	}
	out, err := run(t.Context(), gen.Input{Root: root, Lock: &manifest.Lock{Packs: packs}, Args: names, Flags: liveFlags(t, flags...)})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, root, out.Plan)
	return out
}

// snapshot returns each file under root with its bytes.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// resourceFiles returns the files of plan that ExistingFiles renders for the
// resource notes.
func resourceFiles(plan vfs.Plan) map[string]string {
	want := map[string]string{}
	for _, f := range plan.Files {
		switch f.Path {
		case "api/db/queries/notes.sql", "api/openapi/schemas/note.yaml", "api/openapi/paths/notes.yaml",
			"api/internal/handlers/notes.go", "api/internal/handlers/notes_test.go",
			"api/internal/handlers/notes_history.go", "api/openapi/paths/notes_history.yaml",
			livegen.FeedPath(mustName("note")), mcpToolsPath(mustName("note")):
			want[f.Path] = string(f.Data)
		}
	}
	return want
}

// mustName parses a resource name that is valid.
func mustName(s string) fields.Name {
	name, err := fields.ParseName(s)
	if err != nil {
		panic(err)
	}
	return name
}

// checkFiles compares the files that ExistingFiles returns with want.
func checkFiles(t *testing.T, got []vfs.File, want map[string]string) {
	t.Helper()
	var paths []string
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	if !slices.IsSorted(paths) {
		t.Errorf("the files are not in path order: %v", paths)
	}
	if wantPaths := slices.Sorted(maps.Keys(want)); !slices.Equal(paths, wantPaths) {
		t.Fatalf("paths:\n got %v\nwant %v", paths, wantPaths)
	}
	for _, f := range got {
		if string(f.Data) != want[f.Path] {
			t.Errorf("%s differs from the generator:\n%s", f.Path, lineDiff(want[f.Path], string(f.Data)))
		}
		if f.Class != string(manifest.Scaffold) {
			t.Errorf("%s has the class %q", f.Path, f.Class)
		}
	}
}

// lineDiff returns the first line where got differs from want.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range max(len(w), len(g)) {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("line %d:\nwant: %s\n got: %s", i+1, a, b)
		}
	}
	return ""
}

// TestExistingFilesRoundTrip proves the contract of ADR 0043 section 5.12:
// for an app that spinup g resource of this version wrote, each returned
// file is byte-equal to the file in the app.
func TestExistingFilesRoundTrip(t *testing.T) {
	t.Parallel()
	allTypes := []string{"title:string", "body:text", "count:int", "total:bigint", "ratio:float", "price:decimal", "due_at:time", "due_on:date", "key:uuid", "data:json", "done:bool", "kind:enum:low|high", "memo:text?", "size:int?", "amount:decimal?", "seen:time?", "day:date?", "extra:json?", "flag:bool?", "level:enum:a|b?"}
	for _, tc := range []struct {
		name    string
		project bool
		args    []string
	}{
		{"field types", false, append(append([]string{"note"}, allTypes...), "--no-audit")},
		{"tenant reference", true, []string{"note", "title:string", "project:ref:project", "--no-audit"}},
		{"self reference", false, []string{"note", "title:string", "parent:ref:note?", "--no-audit"}},
		{"user reference", false, []string{"note", "title:string", "user:ref:user", "--shared", "--no-audit"}},
		{"shared", false, []string{"note", "title:string", "--shared", "--no-audit"}},
		{"role", false, []string{"note", "title:string", "--role=manager", "--no-audit"}},
		{"audit", false, []string{"note", "title:string", "api_token:string", "--audit"}},
		{"history role", false, []string{"note", "title:string", "--audit", "--history-role=staff"}},
		{"live", false, []string{"note", "title:string", "--no-audit", "--live"}},
		{"mcp", false, []string{"note", "title:string", "--no-audit", "--mcp"}},
		{"tenant with each option", true, []string{"note", "title:string", "count:int?", "project:ref:project", "parent:ref:note?", "--role=manager", "--history-role=staff", "--audit", "--audit-redact=count", "--live", "--mcp"}},
		{"shared with each option", false, []string{"note", "title:string", "user:ref:user?", "--shared", "--role=manager,staff", "--history-role=manager", "--audit", "--live", "--mcp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, packs := moduleApp(t)
			if tc.project {
				generate(t, root, packs, "project", "name:string", "--no-audit", "--api-only")
			}
			out := generate(t, root, packs, append(tc.args, "--api-only")...)
			before := snapshot(t, root)
			got, err := ExistingFiles(root, "notes")
			if err != nil {
				t.Fatal(err)
			}
			want := resourceFiles(out.Plan)
			for flag, path := range map[string]string{"--audit": "api/internal/handlers/notes_history.go", "--live": "api/internal/live/notes.go", "--mcp": "api/internal/mcp/notes_tools.go", "": "api/internal/handlers/notes_test.go"} {
				if _, ok := want[path]; ok != (flag == "" || slices.Contains(tc.args, flag)) {
					t.Fatalf("the generator plan and %s disagree on %s", flag, path)
				}
			}
			checkFiles(t, got, want)
			if after := snapshot(t, root); !maps.Equal(before, after) {
				t.Fatal("ExistingFiles changed the app")
			}
		})
	}
}

// TestExistingFilesNoTests checks a resource that was generated with
// --no-tests: ExistingFiles returns no CRUD test.
func TestExistingFilesNoTests(t *testing.T) {
	t.Parallel()
	root, packs := moduleApp(t)
	out := generate(t, root, packs, "note", "title:string", "--no-audit", "--no-tests", "--api-only")
	got, err := ExistingFiles(root, "note")
	if err != nil {
		t.Fatal(err)
	}
	checkFiles(t, got, resourceFiles(out.Plan))
}

// tenancyMigration is the migration of ADR 0043 section 15.5 for the old
// tables projects and notes of testdata/moved.
const tenancyMigration = `-- +goose Up
ALTER TABLE projects DISABLE TRIGGER USER;
ALTER TABLE projects ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE projects AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE projects ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);
CREATE INDEX projects_user_id_idx ON projects (user_id);
ALTER TABLE projects ENABLE TRIGGER USER;
ALTER TABLE notes DISABLE TRIGGER USER;
ALTER TABLE notes ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE notes AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE notes ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
ALTER TABLE notes ENABLE TRIGGER USER;
ALTER TABLE notes DROP CONSTRAINT notes_project_id_fkey;
ALTER TABLE notes ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id);
ALTER TABLE notes DROP CONSTRAINT notes_parent_id_fkey;
ALTER TABLE notes ADD CONSTRAINT notes_parent_id_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id);
DROP INDEX notes_user_id_id_idx;
DROP INDEX projects_user_id_id_idx;

-- +goose Down
DO $$
BEGIN
    RAISE EXCEPTION 'cannot move notes back; Try: restore the backup';
END
$$;
`

// movedApp returns an app with the old files of testdata/moved, with or
// without the tenancy migration.
func movedApp(t *testing.T, moved bool) string {
	t.Helper()
	root := authApp(t)
	if err := os.CopyFS(root, os.DirFS("testdata/moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "README.txt")); err != nil {
		t.Fatal(err)
	}
	if moved {
		write(t, root, map[string]string{"api/db/migrations/00010_tenancy.sql": tenancyMigration})
	}
	return root
}

// TestExistingFilesMovedTable starts from the files of the generator of
// commit c1632d14 and the tenancy migration (ADR 0043 section 15.5). The
// result is byte-equal to the files that spinup g resource of this branch
// writes, except the column lists of the query file: the moved table has
// tenant_id last, and the query file follows the order of the table.
func TestExistingFilesMovedTable(t *testing.T) {
	t.Parallel()
	root := movedApp(t, true)
	got, err := ExistingFiles(root, "notes")
	if err != nil {
		t.Fatal(err)
	}
	fresh := tenantApp(t)
	out, err := run(t.Context(), gen.Input{Root: fresh, Args: tenantRefArgs, Flags: flagSet(t, "--api-only")})
	if err != nil {
		t.Fatal(err)
	}
	want := resourceFiles(out.Plan)
	want[movedQueries] = movedColumnOrder(t, want[movedQueries])
	checkFiles(t, got, want)

	// The isolation test of the moved table is the test of a new table.
	path, data, err := TenantTestFile(root, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if want := planFile(t, out.Plan, "notes_tenant_test.go"); path != "api/internal/handlers/notes_tenant_test.go" || string(data) != want {
		t.Fatalf("TenantTestFile = %s:\n%s", path, lineDiff(want, string(data)))
	}
}

func TestExistingFilesErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table, want string
		root              func(t *testing.T) string
	}{
		{"old form", "notes", "the form before tenants", func(t *testing.T) string { return movedApp(t, false) }},
		{"no migration", "tasks", "no migration creates the table", func(t *testing.T) string { return movedApp(t, true) }},
		{"no schema file", "notes", "api/openapi/schemas/note.yaml is missing", func(t *testing.T) string {
			root := movedApp(t, true)
			if err := os.Remove(filepath.Join(root, "api/openapi/schemas/note.yaml")); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"no handler", "notes", "api/internal/handlers/notes.go is missing", func(t *testing.T) string {
			root := movedApp(t, true)
			if err := os.Remove(filepath.Join(root, "api/internal/handlers/notes.go")); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"unknown property", "notes", "no field type gives", func(t *testing.T) string {
			root := movedApp(t, true)
			write(t, root, map[string]string{"api/openapi/schemas/note.yaml": "NoteInput:\n  type: object\n  properties:\n    title:\n      type: array\n"})
			return root
		}},
		{"plain reference to a tenant table", "notes", "composite tenant keys", func(t *testing.T) string {
			root := movedApp(t, true)
			write(t, root, map[string]string{"api/db/migrations/00011_plain.sql": "-- +goose Up\nALTER TABLE notes DROP CONSTRAINT notes_parent_id_fkey;\n"})
			return root
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ExistingFiles(tc.root(t), tc.table)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("error = %v, want %q and a Try: line", err, tc.want)
			}
		})
	}
}
