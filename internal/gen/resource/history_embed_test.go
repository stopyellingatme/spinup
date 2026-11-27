package resource

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func TestHistoryEmbedPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, guard string
		flags       []string
		live        bool
	}{
		{name: "plain resource", guard: "requireUser(user, url);"},
		{name: "role resource", flags: []string{"--role", "manager,staff"}, guard: "requireRole(user, url, 'manager', 'staff');"},
		{name: "history role", flags: []string{"--role", "manager,staff", "--history-role", "manager"}, guard: "requireRole(user, url, 'manager');"},
		{name: "live resource with audit", flags: []string{"--live"}, guard: "requireUser(user, url);", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modules := []string{"auth", "audit"}
			if tc.live {
				modules = append(modules, "live")
			}
			root := embedApp(t, modules, nil)
			out, err := run(t.Context(), gen.Input{Root: root, Lock: &manifest.Lock{Packs: append([]string{"base", "api", "web"}, modules...)}, Args: []string{"note", "title:string"}, Flags: liveFlags(t, append([]string{"--audit"}, tc.flags...)...)})
			if err != nil {
				t.Fatal(err)
			}
			const historyDir = "web/src/routes/notes/[id]/history/"
			for _, path := range []string{"+page.ts", "+page.svelte"} {
				f, ok := out.Plan.Get(historyDir + path)
				if !ok || f.Class != string(manifest.Scaffold) {
					t.Fatalf("history %s = %+v, present = %v", path, f, ok)
				}
			}
			if _, ok := out.Plan.Get(historyDir + "+page.server.ts"); ok {
				t.Fatal("embed history has a server load")
			}
			load, _ := out.Plan.Get(historyDir + "+page.ts")
			source := string(load.Data)
			for _, want := range []string{
				"from '#lib/auth.js';", tc.guard,
				"import { observedFetch } from '#lib/session-watch.js';",
				"import { RESOURCE_DEP, unreachable } from '../../form';",
				"import type { PageLoad } from './$types';",
				"depends(RESOURCE_DEP);", "fetch: observedFetch(fetch)",
				"const id = Number(params.id);",
				"if (!Number.isSafeInteger(id) || id < 1) error(400, 'Invalid record ID. Try: use a positive whole number.');",
				"const cursor = url.searchParams.get('before_id');",
				"const before = cursor === null ? undefined : Number(cursor);",
				"if (before !== undefined && (!Number.isSafeInteger(before) || before < 1)) {",
				"error(422, 'Invalid history cursor. Try: open the newest events.');",
				".GET('/api/notes/{id}/history', {",
				"params: { path: { id }, query: { limit: 50, before_id: before } }",
				"console.error('notes: the history read failed:', err);", "error(503, unreachable);",
				"if (!data) error(response.status, 'Cannot read history. Try: retry the request.');",
				"return { id, events, nextBeforeID: events.length === 50 ? events[events.length - 1].id : null };",
			} {
				if !strings.Contains(source, want) {
					t.Errorf("history load lacks %q:\n%s", want, source)
				}
			}
			parent := strings.Index(source, "const { user } = await parent();")
			guard := strings.Index(source, tc.guard)
			fetch := strings.Index(source, ".GET(")
			if parent < 0 || guard < parent || fetch < guard {
				t.Errorf("history guard must follow parent() and precede the fetch:\n%s", source)
			}
			for _, banned := range []string{"#lib/server/", "__PUBLIC_ORIGIN__", "setHeaders", "liveRefresh", "[[", "]]"} {
				if strings.Contains(source, banned) {
					t.Errorf("history load contains %q", banned)
				}
			}
			view, _ := out.Plan.Get(historyDir + "+page.svelte")
			spec, err := ParseSpec(root, []string{"note", "title:string"}, "resource")
			if err != nil {
				t.Fatal(err)
			}
			wantView, err := renderPage("+page.svelte", historySvelte, newPageData(spec))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(view.Data, wantView) {
				t.Error("embed history does not use the shared history view")
			}
			item, _ := out.Plan.Get("web/src/routes/notes/[id]/+page.svelte")
			link := `<Button href="/notes/{item.id}/history" variant="outline">History</Button>`
			if !strings.Contains(string(item.Data), link) || strings.Index(string(item.Data), link) > strings.Index(string(item.Data), `href="/notes/{item.id}/edit"`) {
				t.Error("item page lacks the History button before Edit")
			}
			if tc.live {
				list, _ := out.Plan.Get("web/src/routes/notes/+page.svelte")
				if !strings.Contains(string(list.Data), "liveRefresh('notes', { invalidate: RESOURCE_DEP });") {
					t.Error("live resource lost its scoped refresh")
				}
			}
		})
	}
}

func TestHistoryEmbedDestroy(t *testing.T) {
	t.Parallel()
	root := embedApp(t, []string{"auth", "audit"}, nil)
	spec := todoSpec(t, root, "title:string")
	spec.Audit.On = true
	pages := planSpec(t, spec)
	if _, err := vfs.Apply(root, pages, vfs.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	var remove vfs.Plan
	for _, path := range Paths(spec.Name) {
		if slices.Contains(pages.Paths(), path) {
			if err := remove.Add(vfs.File{Path: path, Delete: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, path := range []string{"+page.ts", "+page.svelte"} {
		path = "web/src/routes/todos/[id]/history/" + path
		if f, ok := remove.Get(path); !ok || !f.Delete {
			t.Fatalf("resource destroy does not remove %s", path)
		}
	}
	if _, err := vfs.Apply(root, remove, vfs.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"+page.ts", "+page.svelte"} {
		if _, err := os.Stat(filepath.Join(root, "web/src/routes/todos/[id]/history", path)); !os.IsNotExist(err) {
			t.Errorf("history %s remains after destroy: %v", path, err)
		}
	}
}

func TestHistoryEmbedExistingPage(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"+page.ts", "+page.svelte"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			root := embedApp(t, []string{"auth", "audit"}, nil)
			path := "web/src/routes/todos/[id]/history/" + path
			write(t, root, map[string]string{path: "// existing history"})
			spec := todoSpec(t, root, "title:string")
			plan, err := planHistoryPages(spec)
			want := "cannot add history because " + path + " already exists\nTry: review the existing history page"
			if err == nil || err.Error() != want || len(plan.Files) != 0 {
				t.Fatalf("plan = %v, error = %v, want %q", plan.Paths(), err, want)
			}
		})
	}
}

func TestGoldenGenResourceAuditEmbed(t *testing.T) {
	t.Parallel()
	const name = "gen-resource-audit-embed"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	root := embedApp(t, []string{"auth", "audit"}, nil)
	render := func() (fs.FS, error) {
		out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"note", "title:string", "api_token:string"}, Flags: flagSet(t, "--audit", "--role", "manager,staff", "--history-role", "manager")})
		if err != nil {
			return nil, err
		}
		return out.Plan.FS(), nil
	}
	got, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, name, got)
	testutil.Deterministic(t, render)
}
