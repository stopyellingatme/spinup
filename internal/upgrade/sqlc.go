package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stopyellingatme/spinup/internal/db/ops"
	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// sqlcStatus is the run state between the lock commit and the verification. An upgrade
// can add kit migrations and change api/sqlc.yaml, so the sqlc output can be stale, and the
// doctor check sqlc-drift of the verification would fail.
const sqlcStatus = "sqlc"

// sqlcPhase regenerates the sqlc output of a step and reports a change. Tests replace it.
var sqlcPhase = phaseSqlc

// sqlcUnavailable are the go tool messages that mean sqlc cannot start. The doctor check
// sqlc-drift skips on the same messages, so the step skips too and never turns a skip into a
// failure.
var sqlcUnavailable = []string{"module lookup disabled", "GOPROXY=off", "toolchain not available", "cannot find GOROOT", "missing go.sum entry", "updates to go.mod needed", "updates to go.sum needed", "no such tool"}

// phaseSqlc runs the command of spinup db sqlc in the upgrade worktree when api/sqlc.yaml
// exists and api/db/queries holds a query.
func phaseSqlc(ctx context.Context, s *Step) (bool, error) {
	if committedConflicts(s) {
		_, _ = fmt.Fprintln(s.Out, "Skipped sqlc generate: the step has committed conflict markers")
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(s.Worktree, "api", "sqlc.yaml")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect api/sqlc.yaml: %w\nTry: check the upgrade worktree permissions, then run spinup upgrade --continue", err)
	}
	// ops.Sqlc does nothing without a query. Check first, so the output stays quiet.
	queries, err := filepath.Glob(filepath.Join(s.Worktree, filepath.FromSlash(ops.QueriesDir), "*.sql"))
	if err != nil {
		return false, fmt.Errorf("find the queries in %s: %w\nTry: check the file names, then run spinup upgrade --continue", ops.QueriesDir, err)
	}
	if len(queries) == 0 {
		return false, nil
	}
	if err := phasePrint(s, "Regenerate the sqlc output: sqlc generate in api/\n"); err != nil {
		return false, err
	}
	var output bytes.Buffer
	err = ops.Sqlc(ctx, ops.Options{Dir: s.Worktree, Out: &output, ErrOut: &output}, s.Runner)
	if err != nil {
		message := strings.TrimSpace(output.String())
		var notFound *exec.NotFoundError
		if errors.As(err, &notFound) || containsAny(message, sqlcUnavailable) {
			first, _, _ := strings.Cut(message, "\n")
			if first == "" {
				first = err.Error()
			}
			return false, phasePrint(s, "Skipped sqlc generate: cannot run sqlc: %s\n", first)
		}
		why := err.Error()
		var ue *ui.Error
		if errors.As(err, &ue) && ue.Why != "" {
			why = ue.Why
		}
		if message != "" {
			why += "\n" + message
		}
		return false, fmt.Errorf("run sqlc generate in %s: %s\nTry: fix the queries or the migrations in %s, check the output with spinup db sqlc there, then run spinup upgrade --continue", filepath.Join(s.Worktree, "api"), why, s.Worktree)
	}
	result, err := s.Runner.Run(ctx, exec.Cmd{Name: "git", Args: []string{"status", "--porcelain", "--", "api/"}, Dir: s.Worktree})
	if err != nil {
		return false, fmt.Errorf("inspect sqlc changes with git status --porcelain: %w\nTry: check Git in the upgrade worktree and run spinup upgrade --continue", err)
	}
	return len(result.Stdout) != 0, nil
}

func containsAny(message string, parts []string) bool {
	for _, part := range parts {
		if strings.Contains(message, part) {
			return true
		}
	}
	return false
}
