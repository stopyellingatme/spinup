package quick

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func webServerRoot(t *testing.T, packs []string, files ...string) string {
	t.Helper()
	root := t.TempDir()
	lock := manifest.New()
	lock.Packs = packs
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	for _, file := range append([]string{"web/src/routes/+page.svelte", "web/src/routes/+layout.ts", "web/src/lib/api/client.ts", "web/src/hooks.client.ts"}, files...) {
		path := filepath.Join(root, filepath.FromSlash(file))
		if strings.HasSuffix(file, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestWebServerFilesFindsEachPattern(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, want string }{
		{"web/src/hooks.server.ts", "web/src/hooks.server.ts"},
		{"web/src/hooks.server.js", "web/src/hooks.server.js"},
		{"web/src/instrumentation.server.ts", "web/src/instrumentation.server.ts"},
		{"web/src/instrumentation.server.js", "web/src/instrumentation.server.js"},
		{"web/src/lib/server/db.ts", "web/src/lib/server"},
		{"web/src/lib/server/", "web/src/lib/server"},
		{"web/src/routes/+page.server.ts", "web/src/routes/+page.server.ts"},
		{"web/src/routes/notes/[id]/+page.server.js", "web/src/routes/notes/[id]/+page.server.js"},
		{"web/src/routes/(app)/+layout.server.ts", "web/src/routes/(app)/+layout.server.ts"},
		{"web/src/routes/api/health/+server.ts", "web/src/routes/api/health/+server.ts"},
		{"web/src/routes/feed.xml/+server.js", "web/src/routes/feed.xml/+server.js"},
		{"web/node-removed/hooks.server.ts", "web/node-removed"},
		{"web/node-removed/", "web/node-removed"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			root := webServerRoot(t, []string{"base", "api", "web"}, tc.file)
			got := webServerFiles(context.Background(), &doctor.Context{Root: root})
			if got.Status != doctor.Fail || !strings.Contains(got.Message, tc.want) || !strings.Contains(got.Message, "spinup refuses every SvelteKit server file, also a +server.* file with export const prerender = true") || strings.Contains(got.Message, "adapter-static") || got.Try != "follow docs/upgrade/remove-node.md" {
				t.Fatalf("result = %+v, want a failure that names %s", got, tc.want)
			}
		})
	}
}

func TestWebServerFilesListsEachPath(t *testing.T) {
	t.Parallel()
	root := webServerRoot(t, []string{"web"}, "web/src/routes/+server.ts", "web/src/hooks.server.ts", "web/node-removed/")
	got := webServerFiles(context.Background(), &doctor.Context{Root: root})
	want := "web/node-removed, web/src/hooks.server.ts, web/src/routes/+server.ts."
	if got.Status != doctor.Fail || !strings.Contains(got.Message, want) {
		t.Fatalf("result = %+v, want the sorted list %q", got, want)
	}
}

func TestWebServerFilesCleanTree(t *testing.T) {
	t.Parallel()
	root := webServerRoot(t, []string{"base", "api", "web"}, "web/src/routes/+page.ts", "web/src/lib/session.svelte.ts", "web/src/routes/node_modules/+server.js")
	if got := webServerFiles(context.Background(), &doctor.Context{Root: root}); got.Status != doctor.OK || got.Try != "" {
		t.Fatalf("result = %+v, want OK", got)
	}
}

func TestWebServerFilesSkips(t *testing.T) {
	t.Parallel()
	apiOnly := webServerRoot(t, []string{"base", "api"}, "web/src/hooks.server.ts")
	for name, c := range map[string]*doctor.Context{
		"api only":        {Root: apiOnly},
		"outside project": {},
	} {
		if got := webServerFiles(context.Background(), c); got.Status != doctor.Skip {
			t.Fatalf("%s: result = %+v, want skip", name, got)
		}
	}
}

// TestWebServerFilesQuickWarnsOnQuarantine lets spinup dev start while web/node-removed/
// exists: the quick run warns, and the full run still fails.
func TestWebServerFilesQuickWarnsOnQuarantine(t *testing.T) {
	t.Parallel()
	root := webServerRoot(t, []string{"web"}, "web/node-removed/src/hooks.server.ts")
	quick := webServerFiles(context.Background(), &doctor.Context{Root: root, Quick: true})
	if quick.Status != doctor.Warn || !strings.Contains(quick.Message, "web/node-removed/") || quick.Try != "follow docs/upgrade/remove-node.md" {
		t.Fatalf("quick result = %+v, want a warning about web/node-removed/", quick)
	}
	full := webServerFiles(context.Background(), &doctor.Context{Root: root})
	if full.Status != doctor.Fail || !strings.Contains(full.Message, "web/node-removed.") {
		t.Fatalf("full result = %+v, want a failure that names web/node-removed", full)
	}
}

// TestWebServerFilesQuickFailsOnServerFiles keeps a real server file a failure in the
// quick run, also next to the quarantine. The quick message does not list the quarantine.
func TestWebServerFilesQuickFailsOnServerFiles(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"web/src/routes/feed.xml/+server.ts", "web/src/hooks.server.ts", "web/src/routes/+page.server.ts", "web/src/routes/(app)/+layout.server.js", "web/src/lib/server/db.ts"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			root := webServerRoot(t, []string{"web"}, file, "web/node-removed/")
			got := webServerFiles(context.Background(), &doctor.Context{Root: root, Quick: true})
			if got.Status != doctor.Fail || !strings.Contains(got.Message, "cannot run: web/src/") || strings.Contains(got.Message, "node-removed") || got.Try != "follow docs/upgrade/remove-node.md" {
				t.Fatalf("result = %+v, want a failure that names only %s", got, file)
			}
		})
	}
}

func TestServerFilesSkipsQuarantine(t *testing.T) {
	t.Parallel()
	root := webServerRoot(t, []string{"web"}, "web/node-removed/", "web/src/routes/+server.ts")
	got, err := ServerFiles(root)
	if err != nil || len(got) != 1 || got[0] != "web/src/routes/+server.ts" {
		t.Fatalf("ServerFiles = %v, %v, want only web/src/routes/+server.ts", got, err)
	}
	clean := webServerRoot(t, []string{"web"}, "web/node-removed/")
	if got, err := ServerFiles(clean); err != nil || len(got) != 0 {
		t.Fatalf("ServerFiles = %v, %v, want none", got, err)
	}
}

// TestWebServerFilesDevPrerequisite runs the registered check as the dev loop runs its
// prerequisites (internal/devloop prerequisites: every Local quick check with Quick set,
// and a stop on the first failure). The quarantine alone does not stop spinup dev. A
// server file does.
func TestWebServerFilesDevPrerequisite(t *testing.T) {
	t.Parallel()
	var check doctor.Check
	for _, c := range doctor.Checks(doctor.Local, true) {
		if c.ID == "web-server-files" {
			check = c
		}
	}
	if check.Run == nil {
		t.Fatal("web-server-files is not a quick check, so spinup dev does not run it")
	}
	for _, tc := range []struct {
		name  string
		files []string
		want  doctor.Status
	}{
		{"quarantine only", []string{"web/node-removed/src/hooks.server.ts"}, doctor.Warn},
		{"server hook", []string{"web/node-removed/", "web/src/hooks.server.ts"}, doctor.Fail},
		{"endpoint", []string{"web/src/routes/sitemap.xml/+server.ts"}, doctor.Fail},
		{"clean", nil, doctor.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := webServerRoot(t, []string{"web"}, tc.files...)
			c := &doctor.Context{Root: root, Quick: true, Deps: map[string]any{"web": true}}
			if got := check.Run(context.Background(), c); got.Status != tc.want {
				t.Fatalf("dev prerequisite result = %+v, want status %v", got, tc.want)
			}
		})
	}
}

// TestWebServerFilesUpgradeVerify runs the Local checks as the upgrade verification
// runs them (internal/upgrade/verify.go verify: the full run, every Local check without
// Quick set, and a Fail is a failed upgrade). Codemod 0008 always leaves web/node-removed/
// in the upgrade worktree, so that tree must not give a Fail. web-server-files is a quick
// check, so the verification skips it. If the check becomes a non-quick check, the
// quarantine alone must give a Warn in the full run, and this test asks for that.
func TestWebServerFilesUpgradeVerify(t *testing.T) {
	t.Parallel()
	root := webServerRoot(t, []string{"web"}, "web/node-removed/src/hooks.server.ts", "web/node-removed/src/routes/+page.server.ts")
	c := &doctor.Context{Root: root, Deps: map[string]any{"web": true}}
	for _, check := range doctor.Checks(doctor.Local, false) {
		if check.ID != "web-server-files" || check.Quick {
			continue
		}
		if got := check.Run(context.Background(), c); got.Status == doctor.Fail {
			t.Fatalf("upgrade verification result = %+v, want no failure for web/node-removed/ alone", got)
		}
	}
}
