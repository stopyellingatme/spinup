package templates_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// shellEmbedFiles are the files of the embed shell (ADR 0039, section 11.7).
var shellEmbedFiles = []string{
	"web/src/routes/+layout.ts",
	"web/src/routes/+layout.svelte",
	"web/vite.config.js",
}

// shellEmbedModulesPacks is the pack list of the golden row web-embed-modules (ADR 0039, section 11.12).
var shellEmbedModulesPacks = []string{"base", "api", "web", "ci", "auth", "flags", "live", "jobs", "apikeys", "billing", "audit", "mcp", "deploy"}

const shellEmbedModules = "ci,auth,flags,live,jobs,apikeys,billing,audit,mcp"

func shellEmbedRead(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func shellEmbedGolden(t *testing.T, tree, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testutil.RepoRoot(t), "testdata/golden", tree, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// webAppAnswers are the answers of a web app with modules and agent guidance. They hold no
// frontend_mode and no package_manager: the defaults are embed and bun (ADR 0041).
func webAppAnswers(modules string) map[string]any {
	return map[string]any{
		"app_name": "todo", "module": "example.com/todo", "modules": modules, "agent_guidance": true, "auth_oidc": false,
	}
}

func shellEmbedRender(t *testing.T, packs []string, modules string) fs.FS {
	t.Helper()
	return testutil.RenderPack(t, packs, webAppAnswers(modules))
}

func TestEmbedShell(t *testing.T) {
	t.Parallel()

	t.Run("auth-golden-bytes", func(t *testing.T) {
		t.Parallel()
		all := shellEmbedRender(t, embedAuthPacks, "ci,auth,flags,live")
		for _, name := range shellEmbedFiles {
			if got, want := shellEmbedRead(t, all, name), shellEmbedGolden(t, "web-embed-auth", name); got != want {
				t.Errorf("%s differs from the web-embed-auth golden tree", name)
			}
		}
	})

	t.Run("menu-order", func(t *testing.T) {
		t.Parallel()
		all := shellEmbedRender(t, shellEmbedModulesPacks, shellEmbedModules)
		layout := shellEmbedRead(t, all, "web/src/routes/+layout.svelte")
		last := -1
		for _, label := range []string{"'API keys'", "'Feature flags'", "'API plans'", "'Billing'"} {
			at := strings.Index(layout, label)
			if at < 0 {
				t.Fatalf("+layout.svelte has no label %s", label)
			}
			if at <= last {
				t.Errorf("+layout.svelte has the label %s out of order", label)
			}
			last = at
		}
		for _, want := range []string{
			"import { adminRole as apikeysAdminRole } from '#lib/apikeys.gen.js';",
			"data.user?.role === apikeysAdminRole",
			"links={menuLinks}",
		} {
			if !strings.Contains(layout, want) {
				t.Errorf("+layout.svelte has no %q", want)
			}
		}
		load := shellEmbedRead(t, all, "web/src/routes/+layout.ts")
		for _, want := range []string{
			"import { BILLING_DEP, loadBilling } from '#lib/billing.js';",
			"depends(SESSION_DEP, FLAGS_DEP, BILLING_DEP);",
			"billing: base.user ? await loadBilling(fetch) : null, sessionError: null",
			"billing: null, sessionError: message",
		} {
			if !strings.Contains(load, want) {
				t.Errorf("+layout.ts has no %q", want)
			}
		}
	})

	t.Run("billing-only-menu", func(t *testing.T) {
		t.Parallel()
		all := shellEmbedRender(t, []string{"base", "api", "web", "auth", "apikeys", "billing"}, "auth,billing")
		layout := shellEmbedRead(t, all, "web/src/routes/+layout.svelte")
		if !strings.Contains(layout, "'Billing'") || strings.Contains(layout, "'API keys'") || strings.Contains(layout, "apikeysAdminRole") {
			t.Error("a billing render without apikeys must link only Billing")
		}
	})

	t.Run("no-billing", func(t *testing.T) {
		t.Parallel()
		all := shellEmbedRender(t, []string{"base", "api", "web", "auth", "apikeys"}, "auth,apikeys")
		for _, name := range shellEmbedFiles {
			if strings.Contains(shellEmbedRead(t, all, name), "loadBilling") {
				t.Errorf("%s holds loadBilling without the billing module", name)
			}
		}
		if strings.Contains(shellEmbedRead(t, all, "web/src/routes/+layout.svelte"), "'Billing'") {
			t.Error("+layout.svelte links Billing without the billing module")
		}
	})

	t.Run("mcp-proxy", func(t *testing.T) {
		t.Parallel()
		with := shellEmbedRead(t, shellEmbedRender(t, shellEmbedModulesPacks, shellEmbedModules), "web/vite.config.js")
		if !strings.Contains(with, "'/.well-known': { target: apiURL, xfwd: true }") {
			t.Error("vite.config.js with mcp has no /.well-known proxy")
		}
		if !strings.Contains(with, "'/api': { target: apiURL, xfwd: true },\n") {
			t.Error("vite.config.js with mcp has no comma after the /api proxy")
		}
		without := shellEmbedRead(t, shellEmbedRender(t, embedAuthPacks, "ci,auth,flags,live"), "web/vite.config.js")
		if strings.Contains(without, "'/.well-known'") {
			t.Error("vite.config.js without mcp has a /.well-known proxy")
		}
	})

	t.Run("plain-golden-bytes", func(t *testing.T) {
		t.Parallel()
		all := testutil.RenderPack(t, []string{"base", "api", "web", "deploy"}, map[string]any{"app_name": "todo", "module": "example.com/todo"})
		const name = "web/vite.config.js"
		if shellEmbedRead(t, all, name) != shellEmbedGolden(t, "web", name) {
			t.Errorf("%s differs from the web golden tree", name)
		}
	})
}
