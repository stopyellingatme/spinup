package backup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/deploy"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
	"github.com/stopyellingatme/spinup/internal/ui"
)

const restoreLabel = "20261015-082351F"
const liveRelease = "20261015T082351Z-abcdef123456"

func TestRestoreGuardsAndPlan(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name                       string
		know, protected, plan, now bool
		window, want               string
	}{
		{name: "needs i-know", want: "--i-know"},
		{name: "protected", know: true, protected: true, want: "protected environment"},
		{name: "outside window", know: true, window: "Sun 02:00-05:00", want: "outside maintenance window"},
		{name: "bad window", know: true, now: true, window: "bad", want: "invalid maintenance window"},
		{name: "plan", protected: true, plan: true, window: "Sun 02:00-05:00", want: "Plan: Take a safety backup"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", nil)
			path := filepath.Join(dir, "spinup.toml")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tt.protected {
				data = append(data, []byte("protected = true\n")...)
			}
			if tt.window != "" {
				data = append(data, []byte("\n[maintenance]\nwindow = \""+tt.window+"\"\n")...)
			}
			if err = os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			vm := &remote.Fake{}
			var out strings.Builder
			o := RestoreOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm, Out: &out}, Into: "in-place", IKnow: tt.know, Plan: tt.plan, Now: tt.now, Clock: func() time.Time { return time.Date(2026, 10, 15, 3, 0, 0, 0, time.UTC) }}
			err = Restore(context.Background(), o)
			if tt.plan {
				if err != nil || !strings.Contains(out.String(), tt.want) {
					t.Fatalf("plan: %s %v", out.String(), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error: %v", err)
			}
			if len(vm.Calls()) != 0 || len(vm.Uploads()) != 0 {
				t.Fatal("refusal or plan mutated the VM")
			}
		})
	}
}

func TestRestoreLockContention(t *testing.T) {
	t.Parallel()
	vm := &remote.Fake{}
	vm.Expect(deploy.LockArgv("todo")...).Return("", "held", 1)
	info := deploy.LockInfo{Owner: "operator", Acquired: time.Now().UTC(), TTLSeconds: 3600, Release: "busy"}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	vm.Expect("sh", "-c").Return(string(data), "", 0)
	err = Restore(context.Background(), RestoreOptions{Options: Options{Dir: newProject(t, true, "", nil), Env: "staging", Remote: vm}, Into: "in-place", IKnow: true})
	if ui.ExitCode(err) != ui.ExitLocked || !strings.Contains(err.Error(), "deploy lock is held") {
		t.Fatalf("error: %v", err)
	}
	vm.AssertDone(t)
}

func expectRestoreLock(vm *remote.Fake) {
	vm.Expect(deploy.LockArgv("todo")...).Return("", "", 0)
	vm.ExpectUpload("/opt/todo/deploy.lock/owner.json")
}

func TestRestoreInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ fail, extras, replayFail, lifecycle, authOnly, jobsOnly bool }{{}, {fail: true}, {extras: true}, {fail: true, extras: true}, {lifecycle: true}, {authOnly: true}, {jobsOnly: true}, {replayFail: true, lifecycle: true}} {
		fail := tc.fail
		name := "success"
		if tc.authOnly {
			name += " with auth only"
		}
		if tc.jobsOnly {
			name += " with jobs only"
		}
		if tc.lifecycle {
			name += " with lifecycle"
		}
		if fail {
			name = "failure prints recovery command"
		}
		if tc.replayFail {
			name = "replay failure keeps the live color stopped"
		}
		if tc.extras {
			name += " with worker and sidecar"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", nil)
			if tc.authOnly {
				writeLifecycleLock(t, dir, []string{"auth"})
			}
			if tc.jobsOnly {
				writeLifecycleLock(t, dir, []string{"jobs"})
			}
			if tc.lifecycle {
				writeLifecycleLock(t, dir, []string{"auth", "jobs"})
			}
			if err := os.MkdirAll(filepath.Join(dir, "deploy/environments"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "deploy/environments/staging.toml"), []byte("smoke_urls = [\"/ready\"]\n"), 0600); err != nil {
				t.Fatal(err)
			}
			files := []string{"/opt/todo/releases/" + liveRelease + "/compose.yml"}
			if tc.extras {
				// The deployed release has a sidecar, and the local spinup.toml has neither
				// the jobs module nor the service. The stop and the start act on the whole
				// color projects, so the release decides what runs.
				files = append(files, "/opt/todo/releases/"+liveRelease+"/compose.services.yml")
			}
			vm := &remote.Fake{}
			expectRestoreLock(vm)
			vm.ExpectUpload(RemoteConfigPath("todo"))
			// The latest target is selected before the safety backup exists.
			vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
			rel := deploy.Release{Release: liveRelease, Color: deploy.Blue, GitSHA: "abcdef1234567890"}
			if tc.extras {
				rel.Services = []deploy.ReleaseService{{Name: "ocr", Port: 8080, Health: "/healthz"}}
			}
			data, err := json.Marshal(rel)
			if err != nil {
				t.Fatal(err)
			}
			vm.Expect("cat", "/opt/todo/current/release.json").Return(string(data), "", 0)
			vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
			vm.Expect(Command("todo", "--type=full", "--no-expire-auto", "backup")...).Return("", "", 0)
			vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
			vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0) // Re-check before stopping.
			for _, color := range []string{deploy.Blue, deploy.Green} {
				vm.Expect("docker", "ps", "-q", "--filter", "label=com.docker.compose.project=todo-"+color).Return(color+"-api\n"+color+"-worker\n"+color+"-ocr\n", "", 0)
				vm.Expect("docker", "stop", color+"-api", color+"-worker", color+"-ocr").Return("", "", 0)
			}
			vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
			vm.Expect(baseCompose("todo", "stop", "postgres")...).Return("", "", 0)
			restore := vm.Expect(baseCompose("todo", "run", "--rm", "--no-deps", "-T", "--entrypoint", "sh", "postgres")...)
			if fail {
				restore.Return("", "restore failed", 1)
			} else {
				restore.Return("", "", 0)
				vm.Expect(baseCompose("todo", "start", "--wait", "postgres")...).Return("", "", 0)
				dir := "/opt/todo/releases/" + liveRelease
				vm.Expect(deploy.ComposeArgv("todo-migrate", dir, files, "--profile", "migrate", "run", "--rm", "-T", "migrate")...).Return("", "", 0)
				if tc.lifecycle {
					vm.Expect("sh", "-c", `umask 077
mkdir -p -- "${1%/*}" || exit 1
if [ ! -e "$1" ]; then
 : >> "$1" || exit 1
fi`, "spinup-deletions-prepare", "/opt/todo/deletions/tenants.jsonl").Return("", "", 0)
					replay := vm.Expect(deploy.ComposeArgv("todo-migrate", dir, files, "--profile", "migrate", "run", "--rm", "-T", "migrate", "tenants", "replay-deletions", "--file", "/run/deletions/tenants.jsonl")...)
					if tc.replayFail {
						replay.Return("", "fake replay failed", 1)
					} else {
						replay.Return("", "", 0)
					}
				}
				if !tc.replayFail {
					vm.Expect(deploy.ComposeArgv("todo-blue", dir, files, "up", "-d", "--no-deps", "--wait")...).Return("", "", 0)
				}
			}
			vm.Expect("sh", "-c").Return("", "", 0) // Release the lock, also after failure.
			var out, errOut strings.Builder
			var paths []string
			err = Restore(context.Background(), RestoreOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm, Out: &out, ErrOut: &errOut}, Into: "in-place", IKnow: true, Confirm: project.Confirm{}, HTTPGet: func(_ context.Context, url string) (int, []byte, error) {
				paths = append(paths, url)
				return 200, []byte(`{"version":"abcdef123456"}`), nil
			}})
			if !tc.lifecycle && !fail && strings.Count(out.String(), "Skipping tenant deletions: spinup.lock does not include both auth and jobs") != 1 {
				t.Fatalf("skip reason: %s", out.String())
			}
			switch {
			case tc.replayFail:
				if err == nil || !strings.Contains(err.Error(), "replay tenant deletions") || len(paths) != 0 {
					t.Fatalf("replay failure = %v, smoke = %v", err, paths)
				}
				if !strings.Contains(err.Error(), "STOPPED") {
					t.Fatalf("recovery = %v", err)
				}
				for _, call := range vm.Calls() {
					if slices.Contains(call.Argv, "up") {
						t.Fatalf("replay failure started services: %v", call.Argv)
					}
				}
			case fail:
				want := "spinup backup restore --env staging --into in-place --label 20261015-082351F_20261015-082353D --i-know --no-safety-backup --now"
				if err == nil || !strings.Contains(errOut.String(), want) {
					t.Fatalf("recovery: %s %v", errOut.String(), err)
				}
			case err != nil || len(paths) != 3:
				t.Fatalf("restore: %v, smoke: %v", err, paths)
			}
			vm.AssertDone(t)
			if !fail && !tc.replayFail {
				dir := "/opt/todo/releases/" + liveRelease
				for _, want := range [][]string{
					deploy.ComposeArgv("todo-blue", dir, files, "up", "-d", "--no-deps", "--wait"),
					deploy.ComposeArgv("todo-migrate", dir, files, "--profile", "migrate", "run", "--rm", "-T", "migrate"),
				} {
					found := false
					for _, call := range vm.Calls() {
						if slices.Equal(call.Argv, want) {
							found = true
						}
					}
					if !found {
						t.Fatalf("missing exact argv: %v", want)
					}
				}
			}
			joined := ""
			for _, call := range vm.Calls() {
				joined += strings.Join(call.Argv, " ") + "\n"
			}
			if !strings.Contains(joined, "--delta restore") {
				t.Fatal("in-place restore omitted --delta")
			}
		})
	}
}

func TestRestoreNewNeedsNoConfirmation(t *testing.T) {
	t.Parallel()
	vm := &remote.Fake{}
	vm.ExpectUpload(RemoteConfigPath("todo"))
	expectRestoreContainer(t, vm, false, false)
	var out strings.Builder
	err := Restore(context.Background(), RestoreOptions{Options: Options{Dir: newProject(t, true, "", nil), Env: "staging", Remote: vm, Out: &out}, Target: Target{Label: restoreLabel}, Into: "new"})
	if err != nil || !strings.Contains(out.String(), "OpenSSH tunnel: ssh -N -L 5433:127.0.0.1:5433") || !strings.Contains(out.String(), "tenants replay-deletions --file /run/deletions/tenants.jsonl") || !strings.Contains(out.String(), "DATABASE_URL") || !strings.Contains(out.String(), "docker run --rm --network host") || !strings.Contains(out.String(), "/opt/todo/deletions") {
		t.Fatalf("new: %s %v", out.String(), err)
	}
	vm.AssertDone(t)
}

// TestRestoreInPlaceRefusesWebRelease refuses an in-place restore while the live release
// still holds a web image (ADR 0041 §15.1). The refusal comes after the read of
// release.json and before the safety backup and any stop or restart.
func TestRestoreInPlaceRefusesWebRelease(t *testing.T) {
	t.Parallel()
	vm := &remote.Fake{}
	expectRestoreLock(vm)
	vm.ExpectUpload(RemoteConfigPath("todo"))
	vm.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
	rel := deploy.Release{Release: liveRelease, Color: deploy.Blue, GitSHA: "abcdef1234567890", Images: []deploy.Image{{Service: "api", Tag: "todo-api:r1", Ref: "todo-api:r1"}, {Service: "web", Tag: "todo-web:r1", Ref: "todo-web:r1"}}}
	data, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	vm.Expect("cat", "/opt/todo/current/release.json").Return(string(data), "", 0)
	vm.Expect("sh", "-c").Return("", "", 0) // Release the lock.
	var out, errOut strings.Builder
	err = Restore(context.Background(), RestoreOptions{Options: Options{Dir: newProject(t, true, "", nil), Env: "staging", Remote: vm, Out: &out, ErrOut: &errOut}, Into: "in-place", IKnow: true, HTTPGet: func(context.Context, string) (int, []byte, error) {
		t.Error("the refused restore ran a smoke check")
		return 0, nil, nil
	}})
	var ue *ui.Error
	if !errors.As(err, &ue) || ue.Try != "run spinup deploy first" || !strings.Contains(err.Error(), "Cannot restore the live database: the live release "+liveRelease+" has a web container") {
		t.Fatalf("error = %v, want the web release refusal", err)
	}
	vm.AssertDone(t)
	for _, call := range vm.Calls() {
		if slices.Contains(call.Argv, "stop") || slices.Contains(call.Argv, "start") || slices.Contains(call.Argv, "up") || slices.Contains(call.Argv, "backup") {
			t.Errorf("the refused restore ran %v", call.Argv)
		}
	}
	if strings.Contains(errOut.String(), "Safety backup") || strings.Contains(out.String(), "Stopping") {
		t.Fatalf("output: %s %s", out.String(), errOut.String())
	}
}

func TestRestorePlanNamesWebReleaseGuard(t *testing.T) {
	t.Parallel()
	vm := &remote.Fake{}
	var out strings.Builder
	if err := Restore(context.Background(), RestoreOptions{Options: Options{Dir: newProject(t, true, "", nil), Env: "staging", Remote: vm, Out: &out}, Into: "in-place", Plan: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Plan: Resolve and check the restore target\nPlan: Read the live release and stop if it has a web container (Try: run spinup deploy first)\n") || len(vm.Calls()) != 0 {
		t.Fatalf("plan:\n%s", out.String())
	}
}

func TestRestoreReplayPlanOrder(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	vm := &remote.Fake{}
	dir := newProject(t, true, "", nil)
	writeLifecycleLock(t, dir, []string{"auth", "jobs"})
	err := Restore(t.Context(), RestoreOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm, Out: &out}, Into: "in-place", Plan: true})
	if err != nil {
		t.Fatal(err)
	}
	steps := out.String()
	migrate := strings.Index(steps, "Plan: Run migrate with the live release")
	replay := strings.Index(steps, "Plan: Replay tenant deletions")
	start := strings.Index(steps, "Plan: Start the live color")
	if migrate < 0 || replay <= migrate || start <= replay {
		t.Fatalf("plan order: %s", steps)
	}
	if len(vm.Calls()) != 0 {
		t.Fatal("plan ran a command")
	}
}

type replayOutputFailure struct{}

func (replayOutputFailure) Write([]byte) (int, error) { return 0, errors.New("fake output failed") }

func TestPrintNewReplayOutputFailure(t *testing.T) {
	t.Parallel()
	err := printNewReplay(replayOutputFailure{}, "sample")
	if err == nil || !strings.Contains(err.Error(), "print the replay command") || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("output error = %v", err)
	}
}

func writeLifecycleLock(t *testing.T, dir string, packs []string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"schema": 2, "packs": packs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spinup.lock"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreLifecycleRule(t *testing.T) {
	t.Parallel()
	for _, packs := range [][]string{nil, {"auth"}, {"jobs"}, {"auth", "jobs"}} {
		t.Run(strings.Join(packs, "+"), func(t *testing.T) {
			dir := newProject(t, true, "", nil)
			writeLifecycleLock(t, dir, packs)
			vm := &remote.Fake{}
			var out strings.Builder
			err := Restore(t.Context(), RestoreOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm, Out: &out}, Into: "in-place", Plan: true})
			if err != nil {
				t.Fatal(err)
			}
			want := len(packs) == 2
			if strings.Contains(out.String(), "Plan: Replay tenant deletions") != want {
				t.Fatalf("packs %v: %s", packs, out.String())
			}
			if len(vm.Calls()) != 0 {
				t.Fatal("plan reached the VM")
			}
		})
	}
}

func TestRestoreInvalidLifecycleLockBeforeStop(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		dir := newProject(t, true, "", nil)
		path := filepath.Join(dir, "spinup.lock")
		var err error
		if missing {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, []byte("bad"), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		vm := &remote.Fake{}
		err = Restore(t.Context(), RestoreOptions{Options: Options{Dir: dir, Env: "staging", Remote: vm}, Into: "in-place", IKnow: true})
		if err == nil || !strings.Contains(err.Error(), "spinup.lock") || !strings.Contains(err.Error(), "Try:") {
			t.Fatalf("invalid lock = %v", err)
		}
		if len(vm.Calls()) != 0 || len(vm.Uploads()) != 0 {
			t.Fatal("invalid lock changed the VM")
		}
	}
}

func TestRestorePreparesMissingDeleteList(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"existing", "missing file", "missing directory"} {
		vm := newDeletionVM(t, deletionA)
		path := filepath.Join(vm.root, "deletions/tenants.jsonl")
		want := deletionA
		if state != "existing" {
			target := path
			if state == "missing directory" {
				target = filepath.Dir(path)
			}
			if err := os.RemoveAll(target); err != nil {
				t.Fatal(err)
			}
			want = ""
		}
		_, err := vm.Run(t.Context(), remote.Cmd{Argv: []string{"sh", "-c", prepareReplayListScript, "spinup-deletions-prepare", "/opt/todo/deletions/tenants.jsonl"}})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != want {
			t.Fatalf("prepared list = %q, %v", raw, err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("list mode = %v, %v", info, err)
		}
	}
}
