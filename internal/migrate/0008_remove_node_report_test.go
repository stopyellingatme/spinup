package migrate_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/migrate/migratetest"
)

// reportLock marks the route todos as generator-owned, as spinup g resource todo does.
// The entries of the server files carry the hash of the file in the tree, so the route is
// unchanged.
func reportLock() *manifest.Lock {
	lock := &manifest.Lock{Packs: []string{"base", "api", "web"}, Files: map[string]manifest.FileEntry{
		"web/src/routes/todos/+page.svelte":   {Class: manifest.Scaffold, Template: "gen/resource"},
		"web/src/routes/login/+page.svelte":   {Class: manifest.Managed, Template: "auth/files/web/src/routes/login/+page.svelte"},
		"web/src/routes/+page.svelte":         {Class: manifest.Scaffold, Template: "web/files/web/src/routes/+page.svelte"},
		"api/internal/routes/routes_gen.go":   {Class: manifest.Managed, Template: "gen/resource"},
		"deploy/environments/production.toml": {Class: manifest.Managed, Template: "deploy/files/deploy/environments/production.toml.tmpl"},
	}}
	for _, name := range []string{"web/src/routes/todos/+page.server.ts", "web/src/routes/todos/[id]/edit/+page.server.ts"} {
		data, err := os.ReadFile(filepath.Join("testdata", "remove_node", "tree", filepath.FromSlash(name)))
		if err != nil {
			panic(err)
		}
		lock.Files[name] = manifest.FileEntry{Class: manifest.Scaffold, Template: "gen/resource", Hash: manifest.Hash(data), Mode: "0644"}
	}
	return lock
}

// The lines of the tree in testdata/remove_node: the moves first, then the manual steps.
var reportMoves = []string{
	"Migration 0008_remove_node_report: move deploy/Dockerfile.web to web/node-removed/deploy/Dockerfile.web",
	"Migration 0008_remove_node_report: move web/src/hooks.server.ts to web/node-removed/src/hooks.server.ts.1",
	"Migration 0008_remove_node_report: move web/src/instrumentation.server.js to web/node-removed/src/instrumentation.server.js",
	"Migration 0008_remove_node_report: move web/src/lib/server/auth.ts to web/node-removed/src/lib/server/auth.ts",
	"Migration 0008_remove_node_report: move web/src/lib/server/db/pool.ts to web/node-removed/src/lib/server/db/pool.ts",
	"Migration 0008_remove_node_report: move web/src/routes/+layout.server.ts to web/node-removed/src/routes/+layout.server.ts",
	"Migration 0008_remove_node_report: move web/src/routes/healthz/+server.ts to web/node-removed/src/routes/healthz/+server.ts",
	"Migration 0008_remove_node_report: move web/src/routes/login/+page.server.ts to web/node-removed/src/routes/login/+page.server.ts",
	"Migration 0008_remove_node_report: move web/src/routes/todos/+page.server.ts to web/node-removed/src/routes/todos/+page.server.ts",
	"Migration 0008_remove_node_report: move web/src/routes/todos/[id]/edit/+page.server.ts to web/node-removed/src/routes/todos/[id]/edit/+page.server.ts",
}

var reportManual = []string{
	"Manual step: regenerate the pages of web/src/routes/todos: spinup g resource todos <fields> --pages-only --force",
	`Manual step: move your changes of web/node-removed/deploy/Dockerfile.web to deploy/Dockerfile.api (see docs/upgrade/remove-node.md, "deploy")`,
	`Manual step: port web/node-removed/src/hooks.server.ts.1 to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "hooks")`,
	`Manual step: port web/node-removed/src/instrumentation.server.js to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "hooks")`,
	`Manual step: port web/node-removed/src/lib/server/auth.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "server-only module")`,
	`Manual step: port web/node-removed/src/lib/server/db/pool.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "server-only module")`,
	`Manual step: port web/node-removed/src/routes/+layout.server.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "load")`,
	`Manual step: port web/node-removed/src/routes/healthz/+server.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "endpoint")`,
	`Manual step: port web/node-removed/src/routes/login/+page.server.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "actions")`,
	"Manual step: delete web/node-removed/ when the app works. The doctor check web-server-files reports it until then.",
}

// reportLeft are the lines that stay true after the moves, so the second run prints them again.
var reportLeft = []string{
	"Manual step: remove @sveltejs/adapter-node from web/package.json",
	"Manual step: remove packageManager from web/package.json",
	"Manual step: remove web from deploy/environments/production.toml (the web container is gone)",
	"Manual step: remove web from deploy/environments/staging.toml (the web container is gone)",
}

func TestRemoveNodeReportTree(t *testing.T) {
	t.Parallel()
	before, after := filepath.Join("testdata", "remove_node", "tree"), filepath.Join("testdata", "remove_node", "after")
	first := slices.Concat(reportMoves, reportManual, reportLeft)

	// Plan lists the same lines and changes nothing.
	var planned []string
	changes, err := migrate.RemoveNodeReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: before, Lock: reportLock()})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range changes {
		line := change.Desc
		if !strings.HasPrefix(line, "Manual step: ") {
			line = "Migration " + migrate.RemoveNodeReportID + ": " + line
		}
		planned = append(planned, line)
	}
	if !slices.Equal(planned, first) {
		t.Fatalf("Plan:\n%s\nwant:\n%s", strings.Join(planned, "\n"), strings.Join(first, "\n"))
	}

	// Run applies the codemod twice. The second run finds no candidate: it moves nothing and
	// prints only the lines of package.json and the environment files again.
	var out bytes.Buffer
	migratetest.Run(t, migrate.RemoveNodeReportWith(&out), before, after, migratetest.WithLock(reportLock()))
	got := nonEmptyLines(out.String())
	if want := slices.Concat(first, reportLeft); !slices.Equal(got, want) {
		t.Fatalf("printed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRemoveNodeReportNothingToDo(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		// An app with no web pack has no web/ directory.
		"api-only": {"api/go.mod": "module demo\n", "deploy/environments/production.toml": "[replicas]\napi = 2\n"},
		// A new embed app has no server file.
		"embed": {
			"web/package.json":            "{\"devDependencies\": {\"@sveltejs/adapter-static\": \"^3.0.0\"}}\n",
			"web/src/routes/+layout.ts":   "export const ssr = false;\n",
			"web/src/routes/+page.svelte": "<h1>demo</h1>\n",
			"web/src/lib/server.ts":       "// A file named server.ts is not a server file.\n",
			"web/src/lib/servers/a.ts":    "// Neither is a directory named servers.\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := writeTree(t, files)
			var out bytes.Buffer
			migratetest.Run(t, migrate.RemoveNodeReportWith(&out), root, root, migratetest.WithLock(reportLock()))
			if out.Len() != 0 {
				t.Fatalf("printed %q, want nothing", out.String())
			}
		})
	}
}

// TestRemoveNodeReportNeverOverwrites fills the first targets, so the move takes the next suffix.
func TestRemoveNodeReportNeverOverwrites(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{
		"web/src/hooks.server.ts":                  "new\n",
		"web/node-removed/src/hooks.server.ts":     "first\n",
		"web/node-removed/src/hooks.server.ts.1":   "second\n",
		"web/node-removed/src/hooks.server.ts.2/x": "a directory\n",
	})
	var out bytes.Buffer
	if err := migrate.RemoveNodeReportWith(&out).Apply(&migrate.Ctx{Root: root, Lock: &manifest.Lock{}}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"web/node-removed/src/hooks.server.ts":   "first\n",
		"web/node-removed/src/hooks.server.ts.1": "second\n",
		"web/node-removed/src/hooks.server.ts.3": "new\n",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", name, data, err, want)
		}
	}
	if !strings.Contains(out.String(), "move web/src/hooks.server.ts to web/node-removed/src/hooks.server.ts.3\n") {
		t.Fatalf("printed %q, want the suffix .3", out.String())
	}
}

// TestRemoveNodeReportNeverFails turns a failed move into a manual step.
func TestRemoveNodeReportNeverFails(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"web/src/hooks.server.ts": "new\n", "web/node-removed": "a file, not a directory\n"})
	var out bytes.Buffer
	m := migrate.RemoveNodeReportWith(&out)
	changes, err := m.Plan(&migrate.Ctx{Root: root, Lock: &manifest.Lock{}})
	if err != nil || len(changes) == 0 || !strings.HasPrefix(changes[0].Desc, "Manual step: move web/src/hooks.server.ts to web/node-removed/ by hand") {
		t.Fatalf("Plan = %+v, %v", changes, err)
	}
	if err := m.Apply(&migrate.Ctx{Root: root, Lock: &manifest.Lock{}}); err != nil {
		t.Fatalf("Apply failed the upgrade: %v", err)
	}
	if !strings.Contains(out.String(), "Manual step: move web/src/hooks.server.ts to web/node-removed/ by hand") {
		t.Fatalf("printed %q", out.String())
	}
	if data, err := os.ReadFile(filepath.Join(root, "web", "src", "hooks.server.ts")); err != nil || string(data) != "new\n" {
		t.Fatalf("the file moved or changed: %q, %v", data, err)
	}
	if err := m.Apply(&migrate.Ctx{Root: filepath.Join(root, "missing"), Lock: &manifest.Lock{}}); err != nil {
		t.Fatalf("Apply with a missing root failed the upgrade: %v", err)
	}
}

// TestRemoveNodeReportConflictedPackage reads a package.json with conflict markers.
func TestRemoveNodeReportConflictedPackage(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{"web/package.json": "{\n<<<<<<< ours\n  \"packageManager\": \"pnpm@10.0.0\",\n=======\n>>>>>>> theirs\n  \"name\": \"demo\"\n}\n"})
	changes, err := migrate.RemoveNodeReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: root, Lock: &manifest.Lock{}})
	if err != nil || len(changes) != 1 || changes[0].Desc != "Manual step: remove packageManager from web/package.json" {
		t.Fatalf("Plan = %+v, %v", changes, err)
	}
}

// The pnpm workspace file of an old app, as the old web pack rendered it and as a user edited it.
const (
	pristineWorkspace = "allowBuilds:\n  esbuild: true\n"
	editedWorkspace   = "allowBuilds:\n  esbuild: true\n  sharp: true\noverrides:\n  \"lodash@<4.17.21\": 4.17.21\n"
)

var workspaceLines = []string{
	"Migration 0008_remove_node_report: move web/pnpm-workspace.yaml to web/node-removed/pnpm-workspace.yaml",
	"Manual step: move the overrides of web/node-removed/pnpm-workspace.yaml to the overrides key of web/package.json. bun reads trustedDependencies in web/package.json in place of allowBuilds.",
	"Manual step: delete web/node-removed/ when the app works. The doctor check web-server-files reports it until then.",
}

// TestRemoveNodeReportWorkspace covers web/pnpm-workspace.yaml (review finding 1). The engine
// deletes a pristine copy and orphans an edited one. 0008 moves the edited copy, prints the
// manual step, and drops the orphan from the lock. It leaves a pristine tracked copy to the
// engine, as the upgrade preview sees it before the delete.
func TestRemoveNodeReportWorkspace(t *testing.T) {
	t.Parallel()
	tracked := func(data string) *manifest.Lock {
		return &manifest.Lock{Packs: []string{"web"}, Files: map[string]manifest.FileEntry{
			"web/pnpm-workspace.yaml": {Class: manifest.Managed, Template: "web/files/web/pnpm-workspace.yaml", Hash: manifest.Hash([]byte(data)), Mode: "0644"},
		}}
	}
	for _, tc := range []struct {
		name, disk string
		lock       *manifest.Lock
		lines      []string
		moved      bool
	}{
		// After the engine: the edited file is an orphan and has no lock entry.
		{"orphaned", editedWorkspace, &manifest.Lock{Packs: []string{"web"}, Orphans: []string{"deploy/compose.yml", "web/pnpm-workspace.yaml"}}, workspaceLines, true},
		// In the preview: the lock still tracks the file with the old hash.
		{"hash mismatch", editedWorkspace, tracked(pristineWorkspace), workspaceLines, true},
		// In the preview: the engine deletes a pristine file, so 0008 has nothing to do.
		{"pristine", pristineWorkspace, tracked(pristineWorkspace), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := writeTree(t, map[string]string{"web/package.json": "{}\n", "web/pnpm-workspace.yaml": tc.disk})
			want := map[string]string{"web/package.json": "{}\n", "web/pnpm-workspace.yaml": tc.disk}
			if tc.moved {
				want = map[string]string{"web/package.json": "{}\n", "web/node-removed/pnpm-workspace.yaml": tc.disk}
			}
			changes, err := migrate.RemoveNodeReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: before, Lock: tc.lock})
			if err != nil {
				t.Fatal(err)
			}
			var planned []string
			for _, change := range changes {
				line := change.Desc
				if !strings.HasPrefix(line, "Manual step: ") {
					line = "Migration " + migrate.RemoveNodeReportID + ": " + line
				}
				planned = append(planned, line)
			}
			if !slices.Equal(planned, tc.lines) {
				t.Fatalf("Plan:\n%s\nwant:\n%s", strings.Join(planned, "\n"), strings.Join(tc.lines, "\n"))
			}
			var out bytes.Buffer
			migratetest.Run(t, migrate.RemoveNodeReportWith(&out), before, writeTree(t, want), migratetest.WithLock(tc.lock))
			if got := nonEmptyLines(out.String()); !slices.Equal(got, tc.lines) {
				t.Fatalf("printed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.lines, "\n"))
			}
			if slices.Contains(tc.lock.Orphans, "web/pnpm-workspace.yaml") {
				t.Fatalf("the lock keeps the orphan web/pnpm-workspace.yaml: %v", tc.lock.Orphans)
			}
			if tc.name == "orphaned" && !slices.Equal(tc.lock.Orphans, []string{"deploy/compose.yml"}) {
				t.Fatalf("orphans = %v, want only deploy/compose.yml", tc.lock.Orphans)
			}
		})
	}
}

// TestRemoveNodeReportInputs lists the files that the upgrade preview copies for 0008.
func TestRemoveNodeReportInputs(t *testing.T) {
	t.Parallel()
	root := writeTree(t, map[string]string{
		"web/pnpm-workspace.yaml":              "packages: []\n",
		"web/src/routes/api/x/+server.ts":      "export const GET = () => new Response();\n",
		"web/src/routes/+page.svelte":          "<h1>demo</h1>\n",
		"web/src/lib/server/y.ts":              "export const y = 1;\n",
		"web/src/lib/api/client.ts":            "export const client = 1;\n",
		"web/node-removed/src/hooks.server.ts": "old\n",
		"deploy/Dockerfile.web":                "FROM scratch\n",
	})
	got, err := migrate.RemoveNodeReportInputs(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"deploy/Dockerfile.web", "web/node-removed/src/hooks.server.ts", "web/pnpm-workspace.yaml",
		"web/src/lib/server/y.ts", "web/src/routes/api/x/+server.ts",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("inputs = %q, want %q", got, want)
	}
	if got, err := migrate.RemoveNodeReportInputs(t.TempDir()); err != nil || len(got) != 0 {
		t.Fatalf("inputs of an empty tree = %q, %v", got, err)
	}
}

// TestRemoveNodeReportDropsMovedFileEntries covers the dogfood upgrade of 2026-11-27: the
// lock kept the file entries of the generator-owned server pages that 0008 moved, so the lock
// named files that no longer exist and that no generator writes again.
func TestRemoveNodeReportDropsMovedFileEntries(t *testing.T) {
	t.Parallel()
	page := manifest.FileEntry{Class: manifest.Scaffold, Template: "gen/resource", Hash: "h", Mode: "0644"}
	lock := &manifest.Lock{Packs: []string{"web"}, Files: map[string]manifest.FileEntry{
		"web/src/routes/todos/+page.svelte":                 page,
		"web/src/routes/todos/+page.server.ts":              page,
		"web/src/routes/todos/[id]/+page.server.ts":         page,
		"web/src/routes/todos/[id]/edit/+page.server.ts":    page,
		"web/src/routes/todos/new/+page.server.ts":          page,
		"web/src/routes/notes/+page.server.ts":              page, // still on disk: 0008 cannot move it
		"web/src/routes/notes/+page.svelte":                 page, // gone from disk, but no candidate path
		"web/src/lib/server/gone.ts":                        page, // a candidate path that is gone
		"api/internal/routes/routes_gen.go":                 {Class: manifest.Managed, Template: "gen/resource"},
		"web/src/routes/todos/schema.ts":                    page,
		"web/node-removed/src/routes/todos/+page.server.ts": page, // the target is not a candidate
	}}
	root := writeTree(t, map[string]string{
		"web/src/routes/todos/+page.svelte":              "<h1>todos</h1>\n",
		"web/src/routes/todos/+page.server.ts":           "export const load = async () => ({});\n",
		"web/src/routes/todos/[id]/+page.server.ts":      "export const load = async () => ({});\n",
		"web/src/routes/todos/[id]/edit/+page.server.ts": "export const actions = {};\n",
		"web/src/routes/todos/new/+page.server.ts":       "export const actions = {};\n",
		"web/src/routes/todos/schema.ts":                 "export const schema = {};\n",
		"web/src/routes/notes/+page.server.ts/x":         "a directory, so 0008 does not move it\n",
	})
	m := migrate.RemoveNodeReportWith(&bytes.Buffer{})
	c := &migrate.Ctx{Root: root, Lock: lock}
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
	var got []string
	for name := range lock.Files {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{
		"api/internal/routes/routes_gen.go",
		"web/node-removed/src/routes/todos/+page.server.ts",
		"web/src/routes/notes/+page.server.ts",
		"web/src/routes/notes/+page.svelte",
		"web/src/routes/todos/+page.svelte",
		"web/src/routes/todos/schema.ts",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lock files after the first run:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, name := range []string{"web/node-removed/src/routes/todos/+page.server.ts", "web/node-removed/src/routes/todos/[id]/edit/+page.server.ts"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Fatalf("moved file %s: %v", name, err)
		}
	}
	// A second run changes nothing.
	if err := m.Apply(c); err != nil {
		t.Fatal(err)
	}
	var again []string
	for name := range lock.Files {
		again = append(again, name)
	}
	slices.Sort(again)
	if !slices.Equal(again, want) {
		t.Fatalf("lock files after the second run:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(want, "\n"))
	}
}

// routeLines runs the codemod on files and returns the manual steps for the route todos.
func routeLines(t *testing.T, template string, files map[string]string, edited ...string) []string {
	t.Helper()
	root := writeTree(t, files)
	lock := &manifest.Lock{Packs: []string{"web"}, Files: map[string]manifest.FileEntry{}}
	for name, content := range files {
		if strings.HasPrefix(name, "web/src/routes/todos/") && !slices.Contains(edited, name) {
			lock.Files[name] = manifest.FileEntry{Class: manifest.Scaffold, Template: template, Hash: manifest.Hash([]byte(content)), Mode: "0644"}
		}
	}
	changes, err := migrate.RemoveNodeReportWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: root, Lock: lock})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, change := range changes {
		if strings.HasPrefix(change.Desc, "Manual step: ") && !strings.Contains(change.Desc, "delete web/node-removed") {
			lines = append(lines, change.Desc)
		}
	}
	return lines
}

func TestRemoveNodeReportGeneratedRoutes(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"web/src/routes/todos/+page.svelte":        "<h1>todos</h1>\n",
		"web/src/routes/todos/+page.server.ts":     "export const load = async () => ({});\n",
		"web/src/routes/todos/new/+page.server.ts": "export const actions = {};\n",
	}
	for name, tc := range map[string]struct {
		template string
		edited   []string
		want     []string
	}{
		"unchanged gen/resource": {"gen/resource", nil, []string{
			"Manual step: regenerate the pages of web/src/routes/todos: spinup g resource todos <fields> --pages-only --force",
		}},
		"unchanged gen/page": {"gen/page", nil, []string{
			"Manual step: regenerate the pages of web/src/routes/todos: spinup g page ... --force",
		}},
		"changed": {"gen/resource", []string{"web/src/routes/todos/new/+page.server.ts"}, []string{
			"Manual step: do not regenerate the pages of web/src/routes/todos with --force. A regenerate replaces your changes with the default pages.",
			`Manual step: port web/node-removed/src/routes/todos/new/+page.server.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "actions")`,
		}},
		"no entry": {"gen/resource", []string{"web/src/routes/todos/+page.server.ts"}, []string{
			"Manual step: do not regenerate the pages of web/src/routes/todos with --force. A regenerate replaces your changes with the default pages.",
			`Manual step: port web/node-removed/src/routes/todos/+page.server.ts to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "load")`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := routeLines(t, tc.template, files, tc.edited...); !slices.Equal(got, tc.want) {
				t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}
