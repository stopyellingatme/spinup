package migrate_test

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/migrate/migratetest"
)

func TestRemoveNodeRegistered(t *testing.T) {
	t.Parallel()
	for _, want := range []struct {
		id    string
		stage migrate.Stage
	}{{migrate.RemoveNodeID, migrate.Before}, {migrate.RemoveNodeReportID, migrate.After}} {
		m := kitMigration(t, want.id)
		if m.Since != migrate.RemoveNodeSince || m.Stage != want.stage {
			t.Fatalf("%s: Since %q, Stage %d, want %q and %d", want.id, m.Since, m.Stage, migrate.RemoveNodeSince, want.stage)
		}
		pending, err := migrate.Pending("0.0.1", migrate.RemoveNodeSince, nil, want.stage)
		if err != nil || !slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.ID == want.id }) {
			t.Fatalf("%s is not pending up to %s: %v, %v", want.id, migrate.RemoveNodeSince, pending, err)
		}
		pending, err = migrate.Pending(migrate.RemoveNodeSince, migrate.RemoveNodeSince, nil, want.stage)
		if err != nil || slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.ID == want.id }) {
			t.Fatalf("%s is pending from %s: %v, %v", want.id, migrate.RemoveNodeSince, pending, err)
		}
	}
}

func TestRemoveNodeKinds(t *testing.T) {
	t.Parallel()
	const pkg = "{\"name\": \"demo\"}\n"
	for _, tc := range []struct {
		name          string
		packs         []string
		answers       map[string]any
		before, after map[string]string
		lines         []string
	}{
		{
			name:    "node",
			packs:   []string{"base", "api", "web"},
			answers: map[string]any{"app_name": "demo", "frontend_mode": "node", "package_manager": "pnpm"},
			before: map[string]string{
				"web/package.json": pkg, "web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n", "web/pnpm-workspace.yaml": "packages: []\n",
				"web/src/hooks.server.ts": "export const handle = 1;\n", "deploy/environments/production.toml": "[replicas]\nweb = 2\n",
			},
			// web/pnpm-workspace.yaml is a managed file: the engine deletes or orphans it.
			after: map[string]string{
				"web/package.json": pkg, "web/pnpm-workspace.yaml": "packages: []\n",
				"web/src/hooks.server.ts": "export const handle = 1;\n", "deploy/environments/production.toml": "[replicas]\nweb = 2\n",
			},
			lines: []string{
				"Migration 0007_remove_node: drop the answer frontend_mode",
				"Migration 0007_remove_node: drop the answer package_manager",
				"Migration 0007_remove_node: delete the seed web/pnpm-lock.yaml (bun writes web/bun.lock)",
			},
		},
		{
			name:    "pnpm-embed",
			packs:   []string{"base", "api", "web"},
			answers: map[string]any{"app_name": "demo", "frontend_mode": "embed", "package_manager": "pnpm"},
			before:  map[string]string{"web/package.json": pkg, "web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n"},
			after:   map[string]string{"web/package.json": pkg},
			lines: []string{
				"Migration 0007_remove_node: drop the answer frontend_mode",
				"Migration 0007_remove_node: drop the answer package_manager",
				"Migration 0007_remove_node: delete the seed web/pnpm-lock.yaml (bun writes web/bun.lock)",
			},
		},
		{
			// A bun app keeps every file, even a pnpm lockfile that the user added.
			name:    "bun-embed",
			packs:   []string{"base", "api", "web"},
			answers: map[string]any{"app_name": "demo", "frontend_mode": "embed", "package_manager": "bun"},
			before:  map[string]string{"web/package.json": pkg, "web/bun.lock": "{}\n", "web/pnpm-lock.yaml": "user file\n"},
			after:   map[string]string{"web/package.json": pkg, "web/bun.lock": "{}\n", "web/pnpm-lock.yaml": "user file\n"},
			lines: []string{
				"Migration 0007_remove_node: drop the answer frontend_mode",
				"Migration 0007_remove_node: drop the answer package_manager",
			},
		},
		{
			name:    "api-only",
			packs:   []string{"base", "api"},
			answers: map[string]any{"app_name": "demo", "frontend_mode": "node", "package_manager": "pnpm"},
			before:  map[string]string{"api/go.mod": "module demo\n", "web/pnpm-lock.yaml": "user file\n"},
			after:   map[string]string{"api/go.mod": "module demo\n", "web/pnpm-lock.yaml": "user file\n"},
			lines: []string{
				"Migration 0007_remove_node: drop the answer frontend_mode",
				"Migration 0007_remove_node: drop the answer package_manager",
			},
		},
		{
			// An app that a newer binary made holds neither answer: the codemod does nothing.
			name:    "api-only-new",
			packs:   []string{"base", "api"},
			answers: map[string]any{"app_name": "demo"},
			before:  map[string]string{"api/go.mod": "module demo\n"},
			after:   map[string]string{"api/go.mod": "module demo\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lock := &manifest.Lock{Packs: tc.packs, Answers: maps.Clone(tc.answers)}
			before, after := writeTree(t, tc.before), writeTree(t, tc.after)

			// Plan lists the same actions as the lines, and it changes nothing.
			planned, err := migrate.RemoveNodeWith(&bytes.Buffer{}).Plan(&migrate.Ctx{Root: before, Answers: maps.Clone(tc.answers), Lock: lock})
			if err != nil {
				t.Fatal(err)
			}
			var descs []string
			for _, change := range planned {
				descs = append(descs, "Migration "+migrate.RemoveNodeID+": "+change.Desc)
			}
			if !slices.Equal(descs, tc.lines) {
				t.Fatalf("Plan = %q, want %q", descs, tc.lines)
			}

			// Run applies the codemod twice. The second run prints nothing and changes nothing.
			var out bytes.Buffer
			answers := maps.Clone(tc.answers)
			migratetest.Run(t, migrate.RemoveNodeWith(&out), before, after, migratetest.WithAnswers(answers), migratetest.WithLock(lock))
			if got := nonEmptyLines(out.String()); !slices.Equal(got, tc.lines) {
				t.Fatalf("printed %q, want %q", got, tc.lines)
			}
			want := map[string]any{"app_name": "demo"}
			if !maps.Equal(answers, want) {
				t.Fatalf("answers = %v, want %v", answers, want)
			}
			if !maps.Equal(lock.Answers, tc.answers) {
				t.Fatalf("the codemod changed the lock answers: %v", lock.Answers)
			}
		})
	}
}

// TestRemoveNodeOldLocks covers the locks that hold no answer frontend_mode or package_manager
// (review finding 14). A web app before alpha.302 used Node mode and pnpm, so 0007 deletes its
// pnpm seed and the legacy guard blocks it. A dev or test version, a lock at RemoveNodeSince,
// and an API-only lock are not legacy.
func TestRemoveNodeOldLocks(t *testing.T) {
	t.Parallel()
	web := []string{"base", "api", "web"}
	for _, tc := range []struct {
		name    string
		version string
		packs   []string
		answers map[string]any
		legacy  bool
	}{
		{"before alpha.302 with no answers", "0.1.0-alpha.250", web, map[string]any{"app_name": "demo"}, true},
		{"before alpha.302 with no frontend_mode", "0.1.0-alpha.250", web, map[string]any{"package_manager": "bun"}, true},
		{"before alpha.302 with no package_manager", "0.1.0-alpha.250", web, map[string]any{"frontend_mode": "embed"}, true},
		{"before alpha.302 with embed and bun", "0.1.0-alpha.250", web, map[string]any{"frontend_mode": "embed", "package_manager": "bun"}, false},
		{"after alpha.302 with no answers", "0.1.0-alpha.302", web, map[string]any{"app_name": "demo"}, false},
		{"node answer", "0.1.0-alpha.1000", web, map[string]any{"frontend_mode": "node", "package_manager": "pnpm"}, true},
		{"pnpm answer", "0.1.0-alpha.1000", web, map[string]any{"frontend_mode": "embed", "package_manager": "pnpm"}, true},
		{"API-only before alpha.302", "0.1.0-alpha.250", []string{"base", "api"}, map[string]any{}, false},
		{"API-only with node", "0.1.0-alpha.1000", []string{"base", "api"}, map[string]any{"frontend_mode": "node"}, false},
		{"at RemoveNodeSince with node", migrate.RemoveNodeSince, web, map[string]any{"frontend_mode": "node", "package_manager": "pnpm"}, false},
		{"after RemoveNodeSince with no answers", "0.1.0-alpha.5000", web, map[string]any{}, false},
		{"dev version with no answers", "0.0.0-dev", web, map[string]any{}, false},
		{"test version with no answers", "0.0.1", web, map[string]any{}, false},
		{"no version with no answers", "", web, map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lock := &manifest.Lock{TemplateVersion: tc.version, Packs: tc.packs, Answers: tc.answers}
			if got := migrate.LegacyNodeLock(lock); got != tc.legacy {
				t.Fatalf("LegacyNodeLock = %v, want %v", got, tc.legacy)
			}
			root := writeTree(t, map[string]string{"web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n"})
			c := &migrate.Ctx{Root: root, Answers: maps.Clone(tc.answers), Lock: lock}
			changes, err := migrate.RemoveNodeWith(&bytes.Buffer{}).Plan(c)
			if err != nil {
				t.Fatal(err)
			}
			deletes := slices.ContainsFunc(changes, func(change migrate.Change) bool { return change.Path == "web/pnpm-lock.yaml" })
			if deletes != tc.legacy {
				t.Fatalf("0007 deletes web/pnpm-lock.yaml = %v, want %v: %+v", deletes, tc.legacy, changes)
			}
		})
	}
}

// TestRemoveNodeOldLockIdempotent runs 0007 twice on an app before alpha.302. The lock holds
// no answer, so the second run must still see a Node app and find nothing to do.
func TestRemoveNodeOldLockIdempotent(t *testing.T) {
	t.Parallel()
	lock := &manifest.Lock{TemplateVersion: "0.1.0-alpha.250", Packs: []string{"base", "api", "web"}, Answers: map[string]any{"app_name": "demo"}}
	before := writeTree(t, map[string]string{"web/package.json": "{}\n", "web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n"})
	after := writeTree(t, map[string]string{"web/package.json": "{}\n"})
	var out bytes.Buffer
	migratetest.Run(t, migrate.RemoveNodeWith(&out), before, after, migratetest.WithAnswers(map[string]any{"app_name": "demo"}), migratetest.WithLock(lock))
	want := []string{"Migration 0007_remove_node: delete the seed web/pnpm-lock.yaml (bun writes web/bun.lock)"}
	if got := nonEmptyLines(out.String()); !slices.Equal(got, want) {
		t.Fatalf("printed %q, want %q", got, want)
	}
}

// TestRemoveNodeKeepsEnvironmentFiles proves that 0007 never edits an environment file.
func TestRemoveNodeKeepsEnvironmentFiles(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"deploy/environments/production.toml": "[replicas]\nweb = 2\n\n[resources.web]\nmemory = \"256m\"\n",
		"deploy/environments/staging.toml":    "WEB_IMAGE = \"x\"\n",
		"web/pnpm-lock.yaml":                  "lockfileVersion: '9.0'\n",
	}
	root := writeTree(t, files)
	c := &migrate.Ctx{Root: root, Answers: map[string]any{"frontend_mode": "node"}, Lock: &manifest.Lock{Packs: []string{"web"}}}
	if err := migrate.RemoveNodeWith(&bytes.Buffer{}).Apply(c); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deploy/environments/production.toml", "deploy/environments/staging.toml"} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || string(data) != files[name] {
			t.Fatalf("%s = %q, %v, want it unchanged", name, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "web", "pnpm-lock.yaml")); !os.IsNotExist(err) {
		t.Fatalf("web/pnpm-lock.yaml stays: %v", err)
	}
}

func TestRemoveNodeRefusesSeedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web", "pnpm-lock.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &migrate.Ctx{Root: root, Answers: map[string]any{"package_manager": "pnpm"}, Lock: &manifest.Lock{Packs: []string{"web"}}}
	if _, err := migrate.RemoveNodeWith(&bytes.Buffer{}).Plan(c); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("Plan error = %v, want a directory error with a Try line", err)
	}
	if err := migrate.RemoveNodeWith(&bytes.Buffer{}).Apply(c); err == nil {
		t.Fatal("Apply removed a directory")
	}
	if _, ok := c.Answers["package_manager"]; !ok {
		t.Fatal("a failed Apply dropped the answers")
	}
}

// nonEmptyLines splits printed output into lines and drops the empty last line.
func nonEmptyLines(out string) []string {
	var lines []string
	for line := range strings.SplitSeq(out, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
