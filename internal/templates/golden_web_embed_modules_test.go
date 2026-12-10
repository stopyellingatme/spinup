package templates_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// embedModulesGoldenFiles are the files of the golden row web-embed-modules (ADR 0039, section 11.12):
// the embed shell, the apikeys, billing, webhooks, and connect pages, and the Caddyfile.
var embedModulesGoldenFiles = []string{
	"AGENTS.md",
	"web/vite.config.js",
	"web/src/routes/+layout.ts",
	"web/src/routes/+layout.svelte",
	"web/src/lib/apikeys.ts",
	"web/src/lib/billing.ts",
	"web/src/routes/settings/api-keys/+page.ts",
	"web/src/routes/settings/api-keys/+page.svelte",
	"web/src/routes/admin/apikeys/+page.ts",
	"web/src/routes/admin/apikeys/+page.svelte",
	"web/src/routes/pricing/+page.ts",
	"web/src/routes/pricing/+page.svelte",
	"web/src/routes/settings/billing/+page.ts",
	"web/src/routes/settings/billing/+page.svelte",
	"web/src/lib/webhooks-admin.ts",
	"web/src/routes/admin/webhooks/+page.ts",
	"web/src/routes/admin/webhooks/+page.svelte",
	"web/src/lib/connect.ts",
	"web/src/lib/connect-role.ts",
	"web/src/routes/settings/connections/+page.ts",
	"web/src/routes/settings/connections/+page.svelte",
	"deploy/Caddyfile",
}

func TestGoldenWebEmbedModules(t *testing.T) {
	t.Parallel()
	const name = "web-embed-modules"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	render := func() (fs.FS, error) {
		all := shellEmbedRender(t, shellEmbedModulesPacks, shellEmbedModules)
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range embedModulesGoldenFiles {
			data, err := fs.ReadFile(all, file)
			if err != nil {
				return nil, err
			}
			selected[file] = &fstest.MapFile{Data: data, Mode: 0o644}
		}
		return selected, nil
	}
	files, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, name, files)
	testutil.Deterministic(t, render)
}
