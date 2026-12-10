package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/gen"
	_ "github.com/stopyellingatme/spinup/internal/gen/client"
	"github.com/stopyellingatme/spinup/internal/gen/openapi"
	genrun "github.com/stopyellingatme/spinup/internal/gen/run"
)

// openapiPhase refreshes the OpenAPI output of a step. Tests replace it.
var openapiPhase = phaseOpenAPI

func phaseOpenAPI(ctx context.Context, s *Step) (bool, error) {
	if committedConflicts(s) {
		return false, phasePrint(s, "Skipped g openapi: the step has committed conflict markers\n")
	}
	api := filepath.Join(s.Worktree, "api")
	if _, err := os.Stat(filepath.Join(api, "openapi")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, openapiError(err)
	}
	fresh, _, err := openapi.Bundle(api)
	if err != nil {
		return false, openapiError(err)
	}
	path := filepath.Join(api, "openapi/bundle.gen.yaml")
	disk, err := os.ReadFile(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return false, openapiError(err)
	}
	if bytes.Equal(fresh, disk) {
		return false, nil
	}
	if err := phasePrint(s, "Regenerate the OpenAPI output: spinup g openapi\n"); err != nil {
		return false, err
	}
	steps := []gen.PostStep{gen.PostOpenAPI}
	if s.Lock != nil && slices.Contains(s.Lock.Packs, "web") {
		steps = append(steps, gen.PostClient)
	}
	generator := gen.Generator{Name: "openapi", Run: func(context.Context, gen.Input) (*gen.Output, error) { return &gen.Output{PostSteps: steps}, nil }}
	var output bytes.Buffer
	_, err = genrun.Run(ctx, generator, nil, nil, genrun.Options{Root: s.Worktree, Runner: s.Runner, Out: &output})
	if err != nil {
		// The post-step writes the bundle before it starts the tools. Restore it on
		// failure, so --continue detects the stale output and repeats every post-step.
		restore := func() error {
			if missing {
				err := os.Remove(path)
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			return os.WriteFile(path, disk, 0644)
		}
		if restoreErr := restore(); restoreErr != nil {
			return false, openapiError(fmt.Errorf("restore api/openapi/bundle.gen.yaml: %w", restoreErr))
		}
		var notFound *exec.NotFoundError
		if errors.As(err, &notFound) || containsAny(err.Error(), sqlcUnavailable) {
			first, _, _ := strings.Cut(err.Error(), "\n")
			return false, phasePrint(s, "Skipped g openapi: cannot run the tools: %s\n", first)
		}
		return false, openapiError(err)
	}
	result, err := s.Runner.Run(ctx, exec.Cmd{Name: "git", Args: []string{"status", "--porcelain", "--", "api/", "web/"}, Dir: s.Worktree})
	if err != nil {
		return false, openapiError(fmt.Errorf("inspect OpenAPI changes with git status --porcelain: %w", err))
	}
	return len(result.Stdout) > 0, nil
}

func openapiError(err error) error {
	// The generator can nest several recovery hints. Keep one hint for the upgrade.
	var lines []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if !strings.HasPrefix(line, "Try:") {
			lines = append(lines, line)
		}
	}
	return fmt.Errorf("cannot regenerate OpenAPI output: %s\nTry: correct the OpenAPI files or the tool error in the upgrade worktree, then run spinup upgrade --continue", strings.TrimSpace(strings.Join(lines, "\n")))
}
