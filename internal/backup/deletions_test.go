package backup

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/deploy"
	runexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
)

const deletionA = `{"v":1,"tenant_id":41,"removed_at":"2026-12-10T10:00:00Z"}` + "\n"
const deletionB = `{"v":1,"tenant_id":42,"removed_at":"2026-12-10T10:00:00Z"}` + "\n"
const deletionEarly = `{"v":1,"tenant_id":41,"removed_at":"2026-12-09T10:00:00Z"}` + "\n"

type deletionVM struct {
	remote.Fake
	data       string
	writes     int
	concurrent string
}

func (v *deletionVM) Run(_ context.Context, c remote.Cmd) (runexec.Result, error) {
	if c.Stdin == nil {
		return runexec.Result{Stdout: []byte(v.data)}, nil
	}
	raw, err := io.ReadAll(c.Stdin)
	if err != nil {
		return runexec.Result{}, err
	}
	v.data += v.concurrent
	v.concurrent = ""
	v.data += string(raw)
	v.writes++
	if !strings.Contains(c.Argv[2], ">>") || !strings.Contains(c.Argv[2], "sync") {
		return runexec.Result{}, io.ErrUnexpectedEOF
	}
	return runexec.Result{}, nil
}

func (v *deletionVM) Upload(context.Context, []byte, string, fs.FileMode) error {
	panic("the delete list must use append")
}

func TestDeletionsDivergentUnion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := newProject(t, false, "", nil)
	file := filepath.Join(os.Getenv("HOME"), ".config/spinup/deletions/todo-staging.jsonl")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(deletionB), 0644); err != nil {
		t.Fatal(err)
	}
	vm := &deletionVM{data: deletionA}
	o := DeletionsOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm}}
	if err := PullDeletions(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != deletionA+deletionB {
		t.Fatalf("local union = %q, %v", raw, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v, %v", info, err)
	}
	if vm.data != deletionA || vm.writes != 0 {
		t.Fatal("pull changed the VM")
	}
	if err := PushDeletions(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if vm.data != deletionA+deletionB {
		t.Fatalf("VM union = %q", vm.data)
	}
	if err := PushDeletions(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if vm.writes != 1 {
		t.Fatalf("push appended existing IDs: %d", vm.writes)
	}
}

func TestDeletionsEarliestAndOrder(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(file, []byte(deletionB+deletionA), 0600); err != nil {
		t.Fatal(err)
	}
	vm := &deletionVM{data: deletionEarly + deletionA}
	o := DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}
	if err := PullDeletions(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != deletionEarly+deletionB {
		t.Fatalf("merge = %q, %v", raw, err)
	}
}

func TestDeletionsInvalidStopsBeforeWrites(t *testing.T) {
	t.Parallel()
	invalid := []string{`{"v":1,"tenant_id":41,"removed_at":"9999-12-31T23:59:59-01:00"}` + "\n", `{"v":1,"tenant_id":41,"removed_at":"0000-01-01T00:00:00+01:00"}` + "\n", "bad\n", "\n", `{"v":2,"tenant_id":41,"removed_at":"2026-12-10T10:00:00Z"}` + "\n", `{"v":1,"tenant_id":0,"removed_at":"2026-12-10T10:00:00Z"}` + "\n", `{"v":1,"tenant_id":41}` + "\n", strings.TrimSpace(deletionA) + " {}\n", strings.TrimSpace(deletionA[:len(deletionA)-2]) + ",\"extra\":1}\n"}
	for _, push := range []bool{false, true} {
		for _, badLocal := range []bool{false, true} {
			for _, bad := range invalid {
				file := filepath.Join(t.TempDir(), "copy.jsonl")
				local, distant := deletionA, deletionB
				wantFile := "/opt/todo/deletions/tenants.jsonl"
				if badLocal {
					local += bad
					wantFile = file
				} else {
					distant += bad
				}
				if err := os.WriteFile(file, []byte(local), 0644); err != nil {
					t.Fatal(err)
				}
				vm := &deletionVM{data: distant}
				o := DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}
				fn := PullDeletions
				if push {
					fn = PushDeletions
				}
				err := fn(t.Context(), o)
				if err == nil || !strings.Contains(err.Error(), wantFile) || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "\nTry:") {
					t.Fatalf("invalid line error = %v", err)
				}
				raw, readErr := os.ReadFile(file)
				info, statErr := os.Stat(file)
				if readErr != nil || statErr != nil || string(raw) != local || info.Mode().Perm() != 0644 || vm.data != distant || vm.writes != 0 {
					t.Fatal("invalid input changed a file")
				}
			}
		}
	}
}

func TestDeletionsPostReleaseRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, h := range deploy.PostReleaseHooks() {
		if h.Name != "backup-deletions" {
			continue
		}
		vm := &deletionVM{data: deletionA}
		if err := h.Run(t.Context(), &deploy.HookContext{App: "sample", Env: project.Env{Name: "staging"}, Remote: vm}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config/spinup/deletions/sample-staging.jsonl"))
		if err != nil || string(raw) != deletionA {
			t.Fatalf("deploy pull = %q, %v", raw, err)
		}
		return
	}
	t.Fatal("deploy has no delete list pull hook")
}

func TestDeletionsPushPreservesConcurrentAppend(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "copy.jsonl")
	if err := os.WriteFile(file, []byte(deletionB), 0600); err != nil {
		t.Fatal(err)
	}
	extra := `{"v":1,"tenant_id":43,"removed_at":"2026-12-10T11:00:00Z"}` + "\n"
	vm := &deletionVM{data: deletionA, concurrent: extra}
	if err := PushDeletions(t.Context(), DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}); err != nil {
		t.Fatal(err)
	}
	if vm.data != deletionA+extra+deletionB {
		t.Fatalf("concurrent append lost: %q", vm.data)
	}
}
