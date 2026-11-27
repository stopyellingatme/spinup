package templates_test

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestGoldenBunEmbed(t *testing.T) {
	t.Parallel()
	testutil.GoldenSelected(t, "bun-embed")
	render := func() (fs.FS, error) {
		all := testutil.RenderPack(t, []string{"base", "api", "web", "ci", "deploy"}, map[string]any{
			"app_name": "todo", "module": "example.com/todo", "modules": "ci,deploy",
			"package_manager": "bun", "frontend_mode": "embed",
		})
		selected := fstest.MapFS{}
		for _, path := range []string{
			"deploy/Dockerfile.api", ".github/workflows/ci.yml", ".github/workflows/e2e.yml", ".github/workflows/upgrade-check.yml",
		} {
			data, err := fs.ReadFile(all, path)
			if err != nil {
				return nil, err
			}
			selected[path] = &fstest.MapFile{Data: data, Mode: 0644}
		}
		return selected, nil
	}
	testutil.Deterministic(t, render)
	tree, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, "bun-embed", tree)
}
