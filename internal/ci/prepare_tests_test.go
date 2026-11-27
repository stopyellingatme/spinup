package ci_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"go.yaml.in/yaml/v3"
)

type installToolsAction struct {
	Inputs map[string]struct {
		Default string `yaml:"default"`
	} `yaml:"inputs"`
	Runs struct {
		Steps []struct {
			Uses string            `yaml:"uses"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"runs"`
}

func TestPrepareTestsAction(t *testing.T) {
	t.Parallel()
	path := filepath.Join(testutil.RepoRoot(t), ".github", "actions", "prepare-tests", "action.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var action installToolsAction
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	stack, err := stackversions.Load()
	if err != nil {
		t.Fatal(err)
	}

	if got := action.Inputs["warm"].Default; got != "go node bun" {
		t.Errorf("input warm defaults to %q, want %q\nTry: set the default of warm to go node bun", got, "go node bun")
	}
	if got := action.Inputs["tools"].Default; !strings.Contains(" "+got+" ", " bun ") {
		t.Errorf("input tools defaults to %q, which does not install bun\nTry: add bun to the default of tools", got)
	}

	const lock = "internal/gen/service/templates/bun/bun.lock"
	keyed, uses := false, 0
	for _, step := range action.Runs.Steps {
		if strings.Contains(step.With["key"], "'"+lock+"'") {
			keyed = true
		}
		if step.Uses == "" {
			continue
		}
		uses++
		name, sha, ok := strings.Cut(step.Uses, "@")
		pin, known := stack.Actions[name]
		switch {
		case !ok || !known:
			t.Errorf("step uses %q, which has no pin in stackversions.yaml\nTry: add %s to actions", step.Uses, name)
		case sha != pin.SHA:
			t.Errorf("step uses %s at %s, want %s (%s)\nTry: use the SHA from stackversions.yaml", name, sha, pin.SHA, pin.Tag)
		}
	}
	if !keyed {
		t.Errorf("no cache key hashes %s\nTry: add it to the hashFiles list of the cache key", lock)
	}
	if uses == 0 {
		t.Error("found no uses steps; the action layout changed")
	}
}
