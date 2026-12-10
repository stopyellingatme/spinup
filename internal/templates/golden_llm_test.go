package templates_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// llmPacks and llmModules are the render of the golden row llm (ADR 0053 section 10).
var llmPacks = []string{"base", "api", "web", "auth", "jobs", "llm"}

const llmModules = "auth,jobs,llm"

// llmGoldenFiles are the files of the golden row llm.
var llmGoldenFiles = []string{
	"AGENTS.md",
	"api/cmd/api/main.go",
	"api/cmd/worker/main.go",
	"api/db/kit/00024_llm_usage.sql",
	"api/internal/llm/llm.go",
}

// TestLLMPack checks the pack of ADR 0053 section 10.1: its requirements, the classes of its
// files, its fragment, and no page, no generator, and no doctor check.
func TestLLMPack(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "llm")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pack.Requires, []string{"auth", "jobs"}) {
		t.Errorf("requires = %v, want [auth jobs]", pack.Requires)
	}
	if pack.Description == "" {
		t.Error("the pack has no description")
	}
	classes := map[string]string{}
	for _, file := range pack.Files {
		classes[file.Path] = file.Class
	}
	for path, want := range map[string]string{
		"api/db/kit/00024_llm_usage.sql": "seed",
		"api/internal/llm/llm.go":        "scaffold",
	} {
		if got := classes[path]; got != want {
			t.Errorf("%s has the class %q, want %q", path, got, want)
		}
	}
	if len(classes) != 2 {
		t.Errorf("the pack has %d files, want 2: %v", len(classes), classes)
	}
	if _, err := fs.Stat(pack.FS, "fragments/agents-rows.md.tmpl"); err != nil {
		t.Errorf("the pack has no agents rows fragment: %v", err)
	}
	for _, dir := range []string{"embed", "generators", "files/web"} {
		if _, err := fs.Stat(pack.FS, dir); err == nil {
			t.Errorf("the pack has %s, and ADR 0053 section 10.1 gives it no page and no generator", dir)
		}
	}
	if !slices.Contains(agentRowPacks, "llm") {
		t.Error("agentRowPacks does not hold llm")
	}
}

func TestGoldenLLM(t *testing.T) {
	t.Parallel()
	const name = "llm"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	render := func() (fs.FS, error) {
		all := testutil.RenderPack(t, llmPacks, webAppAnswers(llmModules))
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range llmGoldenFiles {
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
