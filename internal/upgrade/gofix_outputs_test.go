package upgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGoFixSeesFreshOutputs: a codemod changes an OpenAPI file, and go fix type-checks the
// API, so the GoFix phase must see the OpenAPI output of the changed file (ADR 0043 section
// 15.13). A failure of the output before go fix keeps the status gofix, and --continue runs
// the output again before go fix. The phase hooks are global. This test runs serially.
func TestGoFixSeesFreshOutputs(t *testing.T) {
	old := CurrentPhases()
	defer SetPhases(old)
	oldAPI, oldSQL := openapiPhase, sqlcPhase
	defer func() { openapiPhase, sqlcPhase = oldAPI, oldSQL }()

	const source, bundle = "api/openapi/paths/notes.yaml", "api/openapi/bundle.gen.yaml"
	const fresh = "/notes: {get: {operationId: listNotes}}\n"
	var calls []string
	failOnce := true
	openapiPhase = func(_ context.Context, s *Step, _ openapiMark) (bool, error) {
		calls = append(calls, "openapi")
		if failOnce {
			failOnce = false
			return false, errors.New("invalid schema\nTry: fix the schema, then run spinup upgrade --continue")
		}
		data, err := os.ReadFile(filepath.Join(s.Worktree, source))
		if err != nil {
			return false, err
		}
		current, _ := os.ReadFile(filepath.Join(s.Worktree, bundle))
		if bytes.Equal(current, data) {
			return false, nil
		}
		writePlanFile(t, s.Worktree, bundle, string(data), 0o644)
		return true, nil
	}
	sqlcPhase = func(context.Context, *Step) (bool, error) {
		calls = append(calls, "sqlc")
		return false, nil
	}
	var seen string
	SetPhases(Phases{
		// The codemod of the step writes the new form of an OpenAPI file.
		Apply: func(_ context.Context, s *Step) error {
			calls = append(calls, "codemod")
			writePlanFile(t, s.Worktree, source, fresh, 0o644)
			return nil
		},
		GoFix: func(_ context.Context, s *Step) (bool, error) {
			calls = append(calls, "gofix")
			data, err := os.ReadFile(filepath.Join(s.Worktree, bundle))
			if err != nil {
				return false, err
			}
			seen = string(data)
			return false, nil
		},
	})
	r, root := runFixture(t, false)
	ctx := context.Background()
	err := r.Run(ctx, Options{To: "0.2.0", Yes: true, NoVerify: true})
	if err == nil || !strings.Contains(err.Error(), "upgrade g openapi failed") || strings.Count(err.Error(), "Try:") != 1 {
		t.Fatalf("error = %v", err)
	}
	state, err := loadState(root)
	if err != nil || state.Status != "gofix" {
		t.Fatalf("state = %+v, error = %v", state, err)
	}
	if seen != "" {
		t.Fatalf("go fix ran after a failed OpenAPI output and saw %q", seen)
	}
	if err := r.Continue(ctx, Options{Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	if seen != fresh {
		t.Fatalf("go fix saw the bundle %q, want the output of the codemod change %q", seen, fresh)
	}
	if got := strings.Join(calls, ", "); got != "codemod, openapi, openapi, sqlc, gofix, openapi, sqlc" {
		t.Fatalf("calls = %s", got)
	}
	log := testGit(t, filepath.Join(root, ".spinup/upgrade/0.2.0"), "log", "--format=%s")
	if strings.Count(log, "spinup upgrade: g openapi") != 1 {
		t.Fatalf("log = %s", log)
	}
}
