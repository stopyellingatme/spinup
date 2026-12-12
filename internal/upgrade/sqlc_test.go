package upgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/exec"
)

const sqlcGenerate = "go tool -modfile=tools.mod sqlc generate"

// sqlcStep is a step whose worktree has api/sqlc.yaml and one query. It has no api/tools.mod,
// so ops.Sqlc runs the plain go tool command and the fake runner sees no tool cache lookup.
func sqlcStep(t *testing.T, fake *exec.Fake) (*Step, *bytes.Buffer) {
	t.Helper()
	s := phaseStep(t)
	writePlanFile(t, s.Worktree, "spinup.toml", "[app]\nname = 'demo'\n", 0644)
	writePlanFile(t, s.Worktree, "api/sqlc.yaml", "version: \"2\"\n", 0644)
	writePlanFile(t, s.Worktree, "api/db/queries/todos.sql", "-- name: ListTodos :many\nSELECT 1;\n", 0644)
	var out bytes.Buffer
	s.Runner, s.Out = fake, &out
	return s, &out
}

func TestSqlcGeneratesAndReportsChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		changed      bool
	}{
		{"changed", " M api/internal/store/models.go\n", true},
		{"no change", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			fake.Expect("go", "tool", "-modfile=tools.mod", "sqlc", "generate")
			fake.Expect("git", "status", "--porcelain", "--", "api/").Return(tc.status, "", 0)
			s, out := sqlcStep(t, fake)
			changed, err := phaseSqlc(context.Background(), s)
			if err != nil || changed != tc.changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			assertPhaseCalls(t, fake, []string{filepath.Join(s.Worktree, "api"), s.Worktree}, sqlcGenerate, "git status --porcelain -- api/")
			if !strings.Contains(out.String(), "Regenerate the sqlc output: sqlc generate in api/") {
				t.Fatalf("output = %q", out.String())
			}
		})
	}
}

func TestSqlcSkips(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Step, fake *exec.Fake)
		print string
	}{
		{"no sqlc.yaml", func(t *testing.T, s *Step, _ *exec.Fake) {
			if err := os.Remove(filepath.Join(s.Worktree, "api/sqlc.yaml")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"no queries", func(t *testing.T, s *Step, _ *exec.Fake) {
			if err := os.Remove(filepath.Join(s.Worktree, "api/db/queries/todos.sql")); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"committed conflicts", func(_ *testing.T, s *Step, _ *exec.Fake) {
			s.Plan = &Plan{Files: []FileDecision{{Path: "api/db/queries/todos.sql", Action: ActionConflict}}}
		}, "Skipped sqlc generate: the step has committed conflict markers"},
		// The doctor check sqlc-drift skips on these, so the step must not fail on them.
		{"offline module cache", func(_ *testing.T, _ *Step, fake *exec.Fake) {
			fake.Expect("go", "tool").Return("", "go: github.com/sqlc-dev/sqlc@v1.30.0: module lookup disabled by GOPROXY=off\n", 1)
		}, "Skipped sqlc generate: cannot run sqlc: go: github.com/sqlc-dev/sqlc@v1.30.0: module lookup disabled by GOPROXY=off"},
		{"no such tool", func(_ *testing.T, _ *Step, fake *exec.Fake) {
			fake.Expect("go", "tool").Return("", "go: no such tool \"sqlc\"\n", 1)
		}, "Skipped sqlc generate: cannot run sqlc: go: no such tool"},
		{"no go", func(_ *testing.T, _ *Step, fake *exec.Fake) {
			fake.Expect("go", "tool").Fail(&exec.NotFoundError{Name: "go"})
		}, "Skipped sqlc generate: cannot run sqlc:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			s, out := sqlcStep(t, fake)
			tc.setup(t, s, fake)
			changed, err := phaseSqlc(context.Background(), s)
			if err != nil || changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			fake.AssertDone(t)
			if tc.print == "" && out.Len() != 0 || !strings.Contains(out.String(), tc.print) {
				t.Fatalf("output = %q, want %q", out.String(), tc.print)
			}
			for _, call := range fake.Calls() {
				if call.Name == "git" {
					t.Fatalf("a skipped step ran %s", call.String())
				}
			}
		})
	}
}

func TestSqlcFailure(t *testing.T) {
	t.Parallel()
	fake := &exec.Fake{}
	fake.Expect("go", "tool").Return("", "# package store\ndb/queries/todos.sql:2:8: column \"titel\" does not exist\n", 1)
	s, _ := sqlcStep(t, fake)
	changed, err := phaseSqlc(context.Background(), s)
	if err == nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	fake.AssertDone(t)
	message := phaseError("sqlc generate", err).Error()
	for _, want := range []string{
		"upgrade sqlc generate failed: run sqlc generate in " + filepath.Join(s.Worktree, "api"),
		"exited with status 1",
		`column "titel" does not exist`,
		"\nTry: ",
		"spinup db sqlc",
		"spinup upgrade --continue",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("error = %s\nwant %q", message, want)
		}
	}
	if strings.Count(message, "Try:") != 1 {
		t.Errorf("error has more than one Try line: %s", message)
	}
}

// TestRunSqlcStepChainAndContinue runs a chain of two steps. The sqlc step runs once for each
// step, commits only a change, and a failure stops the upgrade at the status sqlc, so
// --continue runs the step again. The phase registry is global: this test is serial.
func TestRunSqlcStepChainAndContinue(t *testing.T) {
	oldSqlc := sqlcPhase
	defer func() { sqlcPhase = oldSqlc }()
	var calls []string
	count := map[string]int{}
	sqlcPhase = func(_ context.Context, s *Step) (bool, error) {
		calls = append(calls, s.To.Version)
		count[s.To.Version]++
		// The first call of a step runs before go fix. The second call runs in the status sqlc.
		if s.To.Version == "0.3.0" && count["0.3.0"] == 2 {
			return false, errors.New("run sqlc generate in api: exit 1\nTry: fix the queries, check the output with spinup db sqlc, then run spinup upgrade --continue")
		}
		if s.To.Version == "0.2.0" && count["0.2.0"] == 1 {
			writePlanFile(t, s.Worktree, "api/internal/store/models.go", "package store\n", 0644)
			return true, nil
		}
		return false, nil
	}
	r, root := runFixture(t, false)
	r.Source.(chainSource)["0.3.0"] = planVersion("0.3.0", planSpec{path: "file.txt", data: "third\n"})
	ctx := context.Background()
	err := r.Run(ctx, Options{To: "0.3.0", Yes: true, NoVerify: true})
	if err == nil || !strings.Contains(err.Error(), "upgrade sqlc generate failed") || strings.Count(err.Error(), "Try:") != 1 {
		t.Fatalf("error = %v", err)
	}
	state, err := loadState(root)
	if err != nil || state.Status != sqlcStatus || state.Chain[state.Index] != "0.3.0" {
		t.Fatalf("state = %+v, error = %v", state, err)
	}
	if err := r.Continue(ctx, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, " "); got != "0.2.0 0.2.0 0.3.0 0.3.0 0.3.0" {
		t.Fatalf("sqlc calls = %s", got)
	}
	work := filepath.Join(root, ".spinup/upgrade/0.3.0")
	log := testGit(t, work, "log", "--format=%s")
	if strings.Count(log, "spinup upgrade: sqlc generate") != 1 {
		t.Fatalf("log = %s", log)
	}
	// The sqlc output of 0.2.0 changes before go fix, so its commit comes before the lock.
	if !strings.Contains(log, "spinup upgrade: lock 0.2.0\nspinup upgrade: sqlc generate\nspinup upgrade 0.1.0 -> 0.2.0") {
		t.Fatalf("log = %s", log)
	}
}

// TestLoadStateStatuses keeps the status values of an older CLI and accepts sqlc.
func TestLoadStateStatuses(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"lock", sqlcStatus, "verify"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			root, _ := filepath.EvalSymlinks(t.TempDir())
			state := &runState{Schema: 1, Chain: []string{"0.2.0"}, Worktree: filepath.Join(root, ".spinup", "upgrade", "0.2.0"), Branch: "spinup/upgrade-0.2.0", Status: status, Lock: planLock("old\n", "scaffold"), Plan: &Plan{From: "0.1.0", To: "0.2.0"}}
			if err := saveState(root, state); err != nil {
				t.Fatal(err)
			}
			loaded, err := loadState(root)
			if err != nil || loaded.Status != status {
				t.Fatalf("state = %+v, error = %v", loaded, err)
			}
		})
	}
}
