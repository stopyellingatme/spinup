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
			if got.Status != doctor.Fail || !strings.Contains(got.Message, tc.want) || !strings.Contains(got.Message, "adapter-static cannot run a +server.* file, even with export const prerender = true") || got.Try != "follow docs/upgrade/remove-node.md" {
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
