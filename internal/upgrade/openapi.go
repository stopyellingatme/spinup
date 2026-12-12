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

// openapiMark is the pending mark of the OpenAPI output in the state file. The
// post-step writes the bundle before it starts the tools. A process that stops
// between the two leaves a current bundle and stale output. The mark tells the
// next run to repeat the post-steps (ADR 0043 section 15.13).
type openapiMark struct {
	// Pending reports a generation that an earlier run started and did not finish.
	Pending bool
	// Set saves the mark. The phase calls it before it writes the bundle.
	Set func() error
}

// openapiBundle is the path of the bundle in the worktree.
const openapiBundle = "api/openapi/bundle.gen.yaml"

func phaseOpenAPI(ctx context.Context, s *Step, mark openapiMark) (bool, error) {
	if committedConflicts(s) {
		return false, phasePrint(s, "Skipped g openapi: the step has committed conflict markers\n")
	}
	api := filepath.Join(s.Worktree, "api")
	if _, err := os.Stat(filepath.Join(api, "openapi")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, openapiError(err)
	}
	// The post-step writes the bundle with os.WriteFile, which follows a link. A
	// tracked link can point outside the worktree, so refuse it before each write.
	for _, name := range []string{"api", "api/openapi", openapiBundle} {
		info, err := os.Lstat(filepath.Join(s.Worktree, filepath.FromSlash(name)))
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("cannot regenerate OpenAPI output: %s is a symbolic link, and the upgrade does not write through a link\nTry: replace the symbolic link %s with a regular file in %s, then run spinup upgrade --continue", name, name, s.Worktree)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, openapiError(err)
		}
	}
	fresh, _, err := openapi.Bundle(api)
	if err != nil {
		return false, openapiError(err)
	}
	path := filepath.Join(s.Worktree, filepath.FromSlash(openapiBundle))
	disk, err := os.ReadFile(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return false, openapiError(err)
	}
	// An equal bundle needs no generation, unless an earlier run stopped
	// after the bundle write and before the tools.
	if bytes.Equal(fresh, disk) && !mark.Pending {
		return false, nil
	}
	if err := phasePrint(s, "Regenerate the OpenAPI output: spinup g openapi\n"); err != nil {
		return false, err
	}
	if mark.Set != nil {
		if err := mark.Set(); err != nil {
			return false, err
		}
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
