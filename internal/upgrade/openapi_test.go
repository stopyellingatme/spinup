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
	"github.com/stopyellingatme/spinup/internal/gen/openapi"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

const upgradeAPISpec = "openapi: 3.0.3\ninfo: {title: API, version: 0.1.0}\npaths: {}\ncomponents: {schemas: {}}\n"
const upgradeAPIPath = "/notes: {get: {operationId: listNotes, responses: {'200': {description: OK}}}}\n"
const upgradeAPICommand = "go tool -modfile=tools.mod oapi-codegen -config oapi-codegen.yaml openapi/bundle.gen.yaml"

func openapiStep(t *testing.T, fake *exec.Fake, web bool) (*Step, *bytes.Buffer) {
	t.Helper()
	s := phaseStep(t)
	s.Lock = manifest.New()
	s.Lock.Packs = []string{"api"}
	if web {
		s.Lock.Packs = append(s.Lock.Packs, "web")
	}
	if err := s.Lock.Save(filepath.Join(s.Worktree, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	writePlanFile(t, s.Worktree, "api/openapi/openapi.yaml", upgradeAPISpec, 0644)
	writePlanFile(t, s.Worktree, "api/openapi/paths/notes.yaml", upgradeAPIPath, 0644)
	writePlanFile(t, s.Worktree, "api/openapi/bundle.gen.yaml", "old bundle\n", 0644)
	var out bytes.Buffer
	s.Runner, s.Out = fake, &out
	return s, &out
}
func TestOpenAPIUnchanged(t *testing.T) {
	t.Parallel()
	fake := &exec.Fake{}
	s, out := openapiStep(t, fake, true)
	fresh, _, err := openapi.Bundle(filepath.Join(s.Worktree, "api"))
	if err != nil {
		t.Fatal(err)
	}
	writePlanFile(t, s.Worktree, "api/openapi/bundle.gen.yaml", string(fresh), 0644)
	changed, err := phaseOpenAPI(context.Background(), s)
	if err != nil || changed || out.Len() != 0 {
		t.Fatalf("changed=%v error=%v output=%s", changed, err, out)
	}
	if len(fake.Calls()) != 0 {
		t.Fatal("unchanged bundle ran commands")
	}
}
func TestOpenAPIChanged(t *testing.T) {
	t.Parallel()
	for _, web := range []bool{false, true} {
		t.Run(map[bool]string{false: "api", true: "web"}[web], func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			s, _ := openapiStep(t, fake, web)
			fake.Expect("go", "tool", "-modfile=tools.mod", "oapi-codegen", "-config", "oapi-codegen.yaml", "openapi/bundle.gen.yaml")
			dirs := []string{filepath.Join(s.Worktree, "api")}
			commands := []string{upgradeAPICommand}
			if web {
				fake.Expect("bun", "install", "--frozen-lockfile")
				fake.Expect("bunx", "--bun", "--no-install", "openapi-typescript", "../api/openapi/bundle.gen.yaml", "-o", "src/lib/api/schema.d.ts")
				dirs = append(dirs, filepath.Join(s.Worktree, "web"), filepath.Join(s.Worktree, "web"))
				commands = append(commands, "bun install --frozen-lockfile", "bunx --bun --no-install openapi-typescript ../api/openapi/bundle.gen.yaml -o src/lib/api/schema.d.ts")
			}
			fake.Expect("git", "status", "--porcelain", "--", "api/", "web/").Return(" M api/openapi/bundle.gen.yaml\n", "", 0)
			dirs = append(dirs, s.Worktree)
			commands = append(commands, "git status --porcelain -- api/ web/")
			changed, err := phaseOpenAPI(context.Background(), s)
			if err != nil || !changed {
				t.Fatalf("changed=%v error=%v", changed, err)
			}
			assertPhaseCalls(t, fake, dirs, commands...)
			fresh, _, err := openapi.Bundle(filepath.Join(s.Worktree, "api"))
			if err != nil {
				t.Fatal(err)
			}
			disk, err := os.ReadFile(filepath.Join(s.Worktree, "api/openapi/bundle.gen.yaml"))
			if err != nil || !bytes.Equal(disk, fresh) {
				t.Fatalf("bundle = %s, error=%v", disk, err)
			}
		})
	}
}
func TestOpenAPISkips(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message              string
		missing, conflicts, noSpec bool
	}{
		{name: "no spec", noSpec: true},
		{name: "conflicts", conflicts: true},
		{name: "missing tool", missing: true},
		{name: "offline", message: "go: module lookup disabled by GOPROXY=off\n"},
		{name: "no tool", message: "go: no such tool\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			s, out := openapiStep(t, fake, false)
			switch {
			case tc.noSpec:
				if err := os.RemoveAll(filepath.Join(s.Worktree, "api/openapi")); err != nil {
					t.Fatal(err)
				}
			case tc.conflicts:
				s.Plan = &Plan{Files: []FileDecision{{Path: "api/openapi/paths/notes.yaml", Action: ActionConflict}}}
			case tc.missing:
				fake.Expect("go", "tool").Fail(&exec.NotFoundError{Name: "go"})
			default:
				fake.Expect("go", "tool").Return("", tc.message, 1)
			}
			changed, err := phaseOpenAPI(context.Background(), s)
			if err != nil || changed {
				t.Fatalf("changed=%v error=%v", changed, err)
			}
			fake.AssertDone(t)
			if tc.noSpec {
				if out.Len() != 0 {
					t.Fatalf("output = %s", out)
				}
			} else if strings.Count(out.String(), "Skipped") != 1 {
				t.Fatalf("output = %s", out)
			}
			if !tc.conflicts && !tc.noSpec {
				disk, _ := os.ReadFile(filepath.Join(s.Worktree, "api/openapi/bundle.gen.yaml"))
				if string(disk) != "old bundle\n" {
					t.Fatal("skipped tool left a current bundle")
				}
			}
		})
	}
}
func TestOpenAPIFailureCanRetry(t *testing.T) {
	t.Parallel()
	for _, web := range []bool{false, true} {
		t.Run(map[bool]string{false: "Go types", true: "client"}[web], func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			s, _ := openapiStep(t, fake, web)
			if web {
				fake.Expect("go", "tool")
				fake.Expect("bun", "install")
				fake.Expect("bunx").Return("", "invalid schema\n", 1)
			} else {
				fake.Expect("go", "tool").Return("", "invalid schema\n", 1)
			}
			changed, err := phaseOpenAPI(context.Background(), s)
			if err == nil || changed {
				t.Fatalf("changed=%v error=%v", changed, err)
			}
			message := phaseError("g openapi", err).Error()
			if !strings.Contains(message, "invalid schema") || !strings.Contains(message, "spinup upgrade --continue") || strings.Count(message, "Try:") != 1 {
				t.Fatalf("error = %s", message)
			}
			fake.AssertDone(t)
			fake.Expect("go", "tool")
			if web {
				fake.Expect("bun", "install")
				fake.Expect("bunx")
			}
			fake.Expect("git", "status").Return(" M api/openapi/bundle.gen.yaml\n", "", 0)
			changed, err = phaseOpenAPI(context.Background(), s)
			if err != nil || !changed {
				t.Fatalf("retry changed=%v error=%v", changed, err)
			}
			fake.AssertDone(t)
		})
	}
}

// The phase hooks are global. This test runs serially.
func TestRunOpenAPIBeforeSqlcAndContinue(t *testing.T) {
	oldAPI, oldSQL := openapiPhase, sqlcPhase
	defer func() { openapiPhase, sqlcPhase = oldAPI, oldSQL }()
	var calls []string
	count := map[string]int{}
	openapiPhase = func(_ context.Context, s *Step) (bool, error) {
		calls = append(calls, "openapi "+s.To.Version)
		count[s.To.Version]++
		// The first call of a step runs before go fix. The second call runs in the status sqlc.
		if s.To.Version == "0.3.0" && count["0.3.0"] == 2 {
			return false, errors.New("invalid schema\nTry: fix the schema, then run spinup upgrade --continue")
		}
		if s.To.Version == "0.2.0" && count["0.2.0"] == 1 {
			writePlanFile(t, s.Worktree, "api/openapi/bundle.gen.yaml", "bundle\n", 0644)
			return true, nil
		}
		return false, nil
	}
	sqlcPhase = func(_ context.Context, s *Step) (bool, error) {
		calls = append(calls, "sqlc "+s.To.Version)
		return false, nil
	}
	r, root := runFixture(t, false)
	r.Source.(chainSource)["0.3.0"] = planVersion("0.3.0", planSpec{path: "file.txt", data: "third\n"})
	err := r.Run(context.Background(), Options{To: "0.3.0", Yes: true, NoVerify: true})
	if err == nil || !strings.Contains(err.Error(), "upgrade g openapi failed") {
		t.Fatalf("error = %v", err)
	}
	state, err := loadState(root)
	if err != nil || state.Status != sqlcStatus || state.Chain[state.Index] != "0.3.0" {
		t.Fatalf("state=%+v error=%v", state, err)
	}
	if err := r.Continue(context.Background(), Options{Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ", "); got != "openapi 0.2.0, sqlc 0.2.0, openapi 0.2.0, sqlc 0.2.0, openapi 0.3.0, sqlc 0.3.0, openapi 0.3.0, openapi 0.3.0, sqlc 0.3.0" {
		t.Fatalf("calls = %s", got)
	}
	// The OpenAPI output of 0.2.0 changes before go fix, so its commit comes before the lock.
	log := testGit(t, filepath.Join(root, ".spinup/upgrade/0.3.0"), "log", "--format=%s")
	if strings.Count(log, "spinup upgrade: g openapi") != 1 || !strings.Contains(log, "spinup upgrade: lock 0.2.0\nspinup upgrade: g openapi\nspinup upgrade 0.1.0 -> 0.2.0") {
		t.Fatalf("log = %s", log)
	}
}
