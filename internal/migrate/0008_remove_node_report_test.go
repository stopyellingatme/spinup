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
func reportLock() *manifest.Lock {
	return &manifest.Lock{Packs: []string{"base", "api", "web"}, Files: map[string]manifest.FileEntry{
		"web/src/routes/todos/+page.svelte":   {Class: manifest.Scaffold, Template: "gen/resource"},
		"web/src/routes/login/+page.svelte":   {Class: manifest.Managed, Template: "auth/files/web/src/routes/login/+page.svelte"},
		"web/src/routes/+page.svelte":         {Class: manifest.Scaffold, Template: "web/files/web/src/routes/+page.svelte"},
		"api/internal/routes/routes_gen.go":   {Class: manifest.Managed, Template: "gen/resource"},
		"deploy/environments/production.toml": {Class: manifest.Managed, Template: "deploy/files/deploy/environments/production.toml.tmpl"},
	}}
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
	"Manual step: regenerate the pages of web/src/routes/todos: spinup g resource todos <fields> --pages-only --force (or spinup g page ... --force)",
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
