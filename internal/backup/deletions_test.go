package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	root       string
	beforeRead func()
}

func newDeletionVM(t *testing.T, data string) *deletionVM {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deletions"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deletions/tenants.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return &deletionVM{root: root, data: data}
}

func (v *deletionVM) Run(ctx context.Context, c remote.Cmd) (runexec.Result, error) {
	argv := slices.Clone(c.Argv)
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], "/opt/todo", v.root)
	}
	if len(argv) > 3 && argv[3] == "spinup-deletions-read" && v.beforeRead != nil {
		v.beforeRead()
	}
	if c.Stdin != nil {
		v.writes++
	}
	result, err := (runexec.OSRunner{}).Run(ctx, runexec.Cmd{Name: argv[0], Args: argv[1:], Stdin: c.Stdin, Stdout: c.Stdout, Stderr: c.Stderr})
	if len(c.Argv) == 3 {
		return result, err
	}
	raw, readErr := os.ReadFile(filepath.Join(v.root, "deletions/tenants.jsonl"))
	v.data = string(raw)
	return result, errors.Join(err, readErr)
}

func (v *deletionVM) Upload(_ context.Context, data []byte, path string, mode fs.FileMode) error {
	if !strings.Contains(path, "deploy.lock") {
		panic("the delete list must use append")
	}
	return os.WriteFile(strings.ReplaceAll(path, "/opt/todo", v.root), data, mode)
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
	vm := newDeletionVM(t, deletionA)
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
	vm := newDeletionVM(t, deletionEarly+deletionA)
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
				vm := newDeletionVM(t, distant)
				o := DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}
				fn := PullDeletions
				if push {
					fn = PushDeletions
				}
				err := fn(t.Context(), o)
				if err == nil || !strings.Contains(err.Error(), wantFile) || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "\nTry:") {
					t.Fatalf("invalid line error = %v", err)
				}
				lock, lockErr := deploy.ReadLock(t.Context(), vm, "todo")
				if lockErr != nil || lock != nil {
					t.Fatalf("failed sync left a lock: %v, %v", lock, lockErr)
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
		vm := newDeletionVM(t, deletionA)
		lock, err := deploy.AcquireLock(t.Context(), vm, "todo", deploy.LockOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := lock.Release(t.Context()); err != nil {
				t.Error(err)
			}
		}()
		if err := h.Run(t.Context(), &deploy.HookContext{App: "todo", Env: project.Env{Name: "staging"}, Remote: vm}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config/spinup/deletions/todo-staging.jsonl"))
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
	if err := os.WriteFile(file, []byte(deletionB+deletionEarly), 0600); err != nil {
		t.Fatal(err)
	}
	extra := `{"v":1,"tenant_id":43,"removed_at":"2026-12-10T11:00:00Z"}` + "\n"
	vm := &concurrentDeletionVM{deletionVM: newDeletionVM(t, deletionA), extra: extra}

	if err := PushDeletions(t.Context(), DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}); err != nil {
		t.Fatal(err)
	}
	if vm.data != deletionA+extra+deletionB {
		t.Fatalf("concurrent append lost or cut: %q", vm.data)
	}
}

func TestDeletionsHoldDeployLock(t *testing.T) {
	t.Parallel()
	for _, push := range []bool{false, true} {
		t.Run(map[bool]string{false: "pull", true: "push"}[push], func(t *testing.T) {
			vm := newDeletionVM(t, deletionA)
			file := filepath.Join(t.TempDir(), "copy.jsonl")
			if err := os.WriteFile(file, []byte(deletionB), 0600); err != nil {
				t.Fatal(err)
			}
			o := DeletionsOptions{Options: Options{Dir: newProject(t, false, "", nil), Env: "staging", Remote: vm}, File: file}
			entered, resume := make(chan struct{}), make(chan struct{})
			vm.beforeRead = func() { close(entered); <-resume }
			fn := PullDeletions
			if push {
				fn = PushDeletions
			}
			result := make(chan error, 1)
			go func() { result <- fn(t.Context(), o) }()
			defer close(resume)
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("sync did not read the VM list")
			}
			// Invalid local bytes must not be read while another sync holds the lock.
			other := o
			other.File = filepath.Join(t.TempDir(), "invalid.jsonl")
			if err := os.WriteFile(other.File, []byte("bad\n"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, command := range []func(context.Context, DeletionsOptions) error{PullDeletions, PushDeletions} {
				err := command(t.Context(), other)
				var held *deploy.LockedError
				if !errors.As(err, &held) {
					t.Fatalf("competing sync = %v", err)
				}
			}
			_, err := deploy.AcquireLock(t.Context(), vm, "todo", deploy.LockOptions{})
			var held *deploy.LockedError
			if !errors.As(err, &held) {
				t.Fatalf("competing deploy = %v", err)
			}
			resume <- struct{}{}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			info, err := deploy.ReadLock(t.Context(), vm, "todo")
			if err != nil || info != nil {
				t.Fatalf("sync left a lock: %v, %v", info, err)
			}
		})
	}
}

// concurrentDeletionVM pauses the shell before its append and runs a second writer.
type concurrentDeletionVM struct {
	*deletionVM
	extra string
}

type deletionSignal chan struct{}

func (s deletionSignal) Write(p []byte) (int, error) { s <- struct{}{}; return len(p), nil }

func (v *concurrentDeletionVM) Run(ctx context.Context, c remote.Cmd) (runexec.Result, error) {
	if c.Stdin == nil {
		return v.deletionVM.Run(ctx, c)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ready := make(deletionSignal, 1)
	input, release := io.Pipe()
	defer func() { _ = input.Close() }()
	c.Argv = slices.Clone(c.Argv)
	c.Argv[2] = "printf 'ready\n'\nIFS= read -r signal\n" + c.Argv[2]
	c.Stdin = io.MultiReader(input, c.Stdin)
	c.Stdout = ready
	appended := make(chan error, 1)
	go func() {
		select {
		case <-ready:
		case <-ctx.Done():
			_ = release.CloseWithError(ctx.Err())
			appended <- ctx.Err()
			return
		}
		f, err := os.OpenFile(filepath.Join(v.root, "deletions/tenants.jsonl"), os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, err = io.WriteString(f, v.extra)
			err = errors.Join(err, f.Close())
		}
		if err == nil {
			_, err = io.WriteString(release, "resume\n")
		}
		_ = release.CloseWithError(err)
		appended <- err
	}()
	result, err := v.deletionVM.Run(ctx, c)
	cancel()
	return result, errors.Join(err, <-appended)
}
