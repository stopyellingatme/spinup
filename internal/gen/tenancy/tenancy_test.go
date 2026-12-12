package tenancy

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	genrun "github.com/stopyellingatme/spinup/internal/gen/run"
	"github.com/stopyellingatme/spinup/internal/manifest"
	resources "github.com/stopyellingatme/spinup/internal/tenancy"
)

func put(t *testing.T, root, path, data string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}
func input(t *testing.T) gen.Input {
	t.Helper()
	lock := manifest.New()
	lock.Packs = []string{"api", "auth"}
	lock.Files["api/db/queries/notes.sql"] = manifest.FileEntry{Template: "gen/resource"}
	in := gen.Input{Root: t.TempDir(), Lock: lock}
	put(t, in.Root, "api/db/migrations/00019_notes.sql", `CREATE TABLE notes (id bigint, tenant_id bigint, UNIQUE (tenant_id, id));`)
	return in
}
func listData(t *testing.T, out *gen.Output) string {
	t.Helper()
	if len(out.Plan.Files) != 1 || out.Plan.Files[0].Path != resources.ListPath || out.Plan.Files[0].Class != string(manifest.Seed) {
		t.Fatalf("output = %+v", out)
	}
	if len(out.PostSteps) != 0 {
		t.Fatalf("post steps = %v", out.PostSteps)
	}
	return string(out.Plan.Files[0].Data)
}
func TestPlanNewList(t *testing.T) {
	t.Parallel()
	in := input(t)
	out, err := Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	want := resources.List{Schema: 1, Tables: []resources.Table{{Name: "notes", Scope: resources.ScopeTenant, Generated: true}}}
	if got := listData(t, out); got != string(want.Marshal()) {
		t.Fatalf("list = %s", got)
	}
	if !reflect.DeepEqual(out.Next, []string{"check the scope of each table in spinup.resources.toml", "set confirmed = true and commit the file"}) {
		t.Fatalf("next = %v", out.Next)
	}
	if _, err := os.Stat(filepath.Join(in.Root, resources.ListPath)); !os.IsNotExist(err) {
		t.Fatalf("Plan wrote the list: %v", err)
	}
}
func TestPlanPreservesExistingBytes(t *testing.T) {
	t.Parallel()
	for _, confirmed := range []bool{true, false} {
		t.Run(map[bool]string{true: "confirmed", false: "unconfirmed"}[confirmed], func(t *testing.T) {
			t.Parallel()
			in := input(t)
			data := "# My list.\nschema=1\nconfirmed=" + map[bool]string{true: "true", false: "false"}[confirmed] + "\n\n[[tables]] # Keep this entry.\nname='notes'\nscope='shared'\nreason='chosen by hand'\ngenerated=false\n# Keep the last comment.\n"
			put(t, in.Root, resources.ListPath, data)
			out, err := Plan(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if listData(t, out) != data {
				t.Fatal("complete list changed")
			}
			if confirmed && len(out.Next) != 0 || !confirmed && len(out.Next) != 2 {
				t.Fatalf("next = %v", out.Next)
			}
			put(t, in.Root, "api/db/migrations/00020_imports.sql", `CREATE TABLE imports (id bigint);`)
			out, err = Plan(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			got := listData(t, out)
			if !strings.HasPrefix(got, data) || !strings.Contains(got, `name = "imports"`) {
				t.Fatalf("list = %s", got)
			}
			if !slices.Contains(out.Edits, resources.ListPath) {
				t.Fatalf("edits = %v", out.Edits)
			}
			if len(out.Next) != 2 {
				t.Fatalf("next = %v", out.Next)
			}
			put(t, in.Root, resources.ListPath, got)
			list, _, err := resources.Read(in.Root)
			if err != nil || list.Confirmed != confirmed || len(list.Tables) != 2 {
				t.Fatalf("list = %+v, error = %v", list, err)
			}
		})
	}
}
func TestPlanGuards(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Args = []string{"notes"}
	_, err := Plan(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("error = %v", err)
	}
	in.Args = nil
	in.Lock.Packs = []string{"api"}
	_, err = Plan(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "cannot write the resource list: the app has no auth module\nTry:") {
		t.Fatalf("error = %v", err)
	}
	in.Lock.Packs = []string{"api", "auth"}
	put(t, in.Root, resources.ListPath, "schema = nope\n")
	_, _, want := resources.Read(in.Root)
	_, err = Plan(context.Background(), in)
	if err == nil || err.Error() != want.Error() {
		t.Fatalf("error = %v, want %v", err, want)
	}
}
func TestPlanOldApp(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Lock.TemplateVersion = "0.1.0"
	data, err := os.ReadFile("../../tenancy/testdata/old_todos.sql")
	if err != nil {
		t.Fatal(err)
	}
	put(t, in.Root, "api/db/migrations/00008_create_todos.sql", string(data))
	in.Lock.Files["api/db/queries/todos.sql"] = manifest.FileEntry{Template: "gen/resource"}
	out, err := Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	got := listData(t, out)
	if !strings.Contains(got, "name = \"todos\"\nscope = \"tenant\"\ngenerated = true") {
		t.Fatalf("list = %s", got)
	}
}
func TestRegistered(t *testing.T) {
	t.Parallel()
	g, ok := registry.Lookup("tenancy")
	if !ok || g.Run == nil {
		t.Fatal("tenancy is not registered")
	}
}

func TestRunOldApp(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Lock.TemplateVersion = "0.1.0"
	data, err := os.ReadFile("../../tenancy/testdata/old_todos.sql")
	if err != nil {
		t.Fatal(err)
	}
	put(t, in.Root, "api/db/migrations/00008_create_todos.sql", string(data))
	in.Lock.Files["api/db/queries/todos.sql"] = manifest.FileEntry{Class: manifest.Seed, Template: "gen/resource"}
	in.Lock.Files["api/db/queries/notes.sql"] = manifest.FileEntry{Class: manifest.Seed, Template: "gen/resource"}
	if err := in.Lock.Save(filepath.Join(in.Root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	g, _ := registry.Lookup("tenancy")
	if _, err := genrun.Run(t.Context(), g, nil, nil, genrun.Options{Root: in.Root}); err != nil {
		t.Fatal(err)
	}
	list, found, err := resources.Read(in.Root)
	if err != nil || !found {
		t.Fatalf("found=%v error=%v", found, err)
	}
	entry, ok := list.Find("todos")
	if !ok || entry.Scope != resources.ScopeTenant || !entry.Generated {
		t.Fatalf("entry=%+v found=%v", entry, ok)
	}
}
