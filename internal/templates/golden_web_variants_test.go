package templates_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// TestGoldenWebVariants renders the web app for each API client (ADR 0041: embed mode and bun only).
func TestGoldenWebVariants(t *testing.T) {
	t.Parallel()
	testutil.GoldenSelected(t, "web-variants")
	for _, api := range []string{"openapi-fetch", "heyapi"} {
		t.Run(api, func(t *testing.T) {
			t.Parallel()
			render := func() (fs.FS, error) {
				all := testutil.RenderPack(t, []string{"base", "api", "web", "ci", "deploy"}, map[string]any{"app_name": "todo", "module": "example.com/todo", "api_client": api})
				selected := fstest.MapFS{}
				err := fs.WalkDir(all, ".", func(path string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return err
					}
					if !strings.HasPrefix(path, "web/src/lib/api/") && path != "web/package.json" && path != "web/bun.lock" && path != ".github/workflows/ci.yml" && path != ".github/workflows/e2e.yml" {
						return nil
					}
					data, err := fs.ReadFile(all, path)
					if err != nil {
						return err
					}
					selected[path] = &fstest.MapFile{Data: data, Mode: 0644}
					return nil
				})
				return selected, err
			}
			tree, err := render()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fs.Stat(tree, "web/bun.lock"); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{".github/workflows/ci.yml", ".github/workflows/e2e.yml"} {
				data, err := fs.ReadFile(tree, path)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), "oven-sh/setup-bun") || strings.Contains(string(data), "setup-node") || strings.Contains(string(data), "pnpm") {
					t.Fatalf("bun workflow %s:\n%s", path, data)
				}
			}
			client, err := fs.ReadFile(tree, "web/src/lib/api/client.ts")
			if err != nil {
				t.Fatal(err)
			}
			if api == "heyapi" && !strings.Contains(string(client), "./client/client.gen") {
				t.Fatal("heyapi wrapper does not import the generated client")
			}
			testutil.Golden(t, "web-variants/embed-bun-"+api, tree)
			testutil.Deterministic(t, render)
		})
	}
}

func TestBunWorkflows(t *testing.T) {
	t.Parallel()
	tree := renderCI(t, true, map[string]any{"app_name": "todo", "modules": "ci,deploy,backups", "api_client": "heyapi"})
	checkCITree(t, tree)
	workflow := readCIFile(t, tree, ".github/workflows/e2e.yml")
	if !strings.Contains(workflow, "go run -tags embedweb") || strings.Contains(workflow, "node build") {
		t.Fatal("the e2e workflow does not serve the embedded build")
	}
	if _, err := fs.Stat(tree, "deploy/Dockerfile.web"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the CI render holds deploy/Dockerfile.web: %v", err)
	}
}
