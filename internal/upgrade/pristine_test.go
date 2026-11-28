package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

const (
	pristineA = "api/internal/handlers/todos_test.go" // pristine: the step rewrites it
	pristineB = "api/internal/handlers/notes_test.go" // edited by the user before the upgrade
	pristineC = "api/internal/handlers/tags_test.go"  // pristine: the step deletes it
	pristineD = "api/internal/handlers/same_test.go"  // pristine: the step keeps its bytes
	pristineE = "api/internal/handlers/extra_test.go" // new file with no lock entry
)

func genEntry(data string) manifest.FileEntry {
	return manifest.FileEntry{Class: manifest.Scaffold, Template: "gen/resource", Hash: manifest.Hash([]byte(data)), Mode: "0644"}
}

func TestPristineRefresh(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lock := planLock("old\n", "scaffold")
	files := map[string]string{"file.txt": "old\n", pristineA: "package a\n", pristineB: "package b\n// user\n", pristineC: "package c\n", pristineD: "package d\n"}
	for name, data := range files {
		writePlanFile(t, root, name, data, 0644)
	}
	lock.Files[pristineA] = genEntry("package a\n")
	lock.Files[pristineB] = genEntry("package b\n")
	lock.Files[pristineC] = genEntry("package c\n")
	lock.Files[pristineD] = genEntry("package d\n")
	set, err := pristineFiles(root, lock)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{pristineA: genEntry("package a\n").Hash, pristineC: genEntry("package c\n").Hash, pristineD: genEntry("package d\n").Hash}
	if !maps.Equal(set, want) {
		t.Fatalf("pristine set = %v, want %v", set, want)
	}
	// The step rewrites A and B and the pack file, deletes C, and adds E.
	writePlanFile(t, root, pristineA, "package a\n// fixed\n", 0644)
	writePlanFile(t, root, pristineB, "package b\n// user\n// fixed\n", 0644)
	writePlanFile(t, root, "file.txt", "new\n", 0644)
	writePlanFile(t, root, pristineE, "package e\n", 0644)
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(pristineC))); err != nil {
		t.Fatal(err)
	}
	before := maps.Clone(lock.Files)
	for run := range 2 {
		if err := refreshPristine(root, lock, set); err != nil {
			t.Fatal(err)
		}
		expect := maps.Clone(before)
		expect[pristineA] = genEntry("package a\n// fixed\n")
		if !maps.Equal(lock.Files, expect) {
			t.Fatalf("run %d: lock files = %+v, want %+v", run+1, lock.Files, expect)
		}
	}
	// A path that the lock no longer holds, or that a pack now owns, stays as it is.
	delete(lock.Files, pristineA)
	lock.Files[pristineD] = manifest.FileEntry{Class: manifest.Managed, Template: "base/same.tmpl", Hash: "sha256:pack", Mode: "0644"}
	writePlanFile(t, root, pristineD, "package d\n// pack\n", 0644)
	if err := refreshPristine(root, lock, set); err != nil {
		t.Fatal(err)
	}
	if _, ok := lock.Files[pristineA]; ok || lock.Files[pristineD].Hash != "sha256:pack" {
		t.Fatalf("lock files = %+v", lock.Files)
	}
}

func TestPristineNoGeneratorFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writePlanFile(t, root, "file.txt", "old\n", 0644)
	lock := planLock("old\n", "scaffold")
	set, err := pristineFiles(root, lock)
	if err != nil || set != nil {
		t.Fatalf("set = %v, error = %v", set, err)
	}
	before := maps.Clone(lock.Files)
	writePlanFile(t, root, "file.txt", "new\n", 0644)
	if err := refreshPristine(root, lock, set); err != nil || !maps.Equal(lock.Files, before) {
		t.Fatalf("lock files = %+v, error = %v", lock.Files, err)
	}
	if set, err := pristineFiles(root, nil); err != nil || set != nil {
		t.Fatalf("nil lock: set = %v, error = %v", set, err)
	}
}

// pristineRunFixture is runFixture with four generator files in the lock. B has a user edit.
func pristineRunFixture(t *testing.T, edit bool) (*Runner, string) {
	t.Helper()
	r, root := runFixture(t, edit)
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{pristineA: "package a\n", pristineB: "package b\n", pristineC: "package c\n", pristineD: "package d\n"} {
		lock.Files[name] = genEntry(data)
		if name == pristineB {
			data += "// user\n"
		}
		writePlanFile(t, root, name, data, 0644)
	}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "add", ".")
	testGit(t, root, "commit", "-m", "generated resources")
	return r, root
}

func appendOnce(t *testing.T, root, name, line string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), line) {
		writePlanFile(t, root, name, string(data)+line, 0644)
	}
}

// pristinePhases rewrite A in Before, GoFix, and After, rewrite B, delete C, and add E. The
// fail map names the phases that fail once.
func pristinePhases(t *testing.T, fail map[string]bool) Phases {
	once := func(name string) error {
		if fail[name] {
			fail[name] = false
			return errors.New("interrupted " + name)
		}
		return nil
	}
	return Phases{
		Before: func(_ context.Context, s *Step) error {
			appendOnce(t, s.Worktree, pristineA, "// before "+s.To.Version+"\n")
			return once("before")
		},
		GoFix: func(_ context.Context, s *Step) (bool, error) {
			appendOnce(t, s.Worktree, pristineA, "// gofix "+s.To.Version+"\n")
			return true, once("gofix")
		},
		After: func(_ context.Context, s *Step) error {
			appendOnce(t, s.Worktree, pristineA, "// after "+s.To.Version+"\n")
			appendOnce(t, s.Worktree, pristineB, "// after "+s.To.Version+"\n")
			appendOnce(t, s.Worktree, pristineE, "// new\n")
			if err := os.Remove(filepath.Join(s.Worktree, filepath.FromSlash(pristineC))); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return once("after")
		},
		Verify: func(context.Context, *Step) error { return once("verify") },
	}
}

// checkPristineLock checks the lock of the finished upgrade against the files of the worktree.
func checkPristineLock(t *testing.T, work string, refreshed bool) map[string]manifest.FileEntry {
	t.Helper()
	lock, err := manifest.Load(filepath.Join(work, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(work, filepath.FromSlash(pristineA)))
	if err != nil {
		t.Fatal(err)
	}
	if got := lock.Files[pristineA].Hash == manifest.Hash(data); got != refreshed {
		t.Fatalf("A hash matches the file: %v, want %v (lock %s, file %s)", got, refreshed, lock.Files[pristineA].Hash, manifest.Hash(data))
	}
	if lock.Files[pristineA].Template != "gen/resource" || lock.Files[pristineA].Class != manifest.Scaffold || lock.Files[pristineA].Mode != "0644" {
		t.Fatalf("A entry = %+v", lock.Files[pristineA])
	}
	for name, data := range map[string]string{pristineB: "package b\n", pristineC: "package c\n", pristineD: "package d\n"} {
		got, ok := lock.Files[name]
		// The plan of a later step drops the entry of a file that an earlier step deleted.
		if !ok && name == pristineC {
			continue
		}
		if got != genEntry(data) {
			t.Fatalf("%s entry = %+v, want %+v", name, got, genEntry(data))
		}
	}
	if _, ok := lock.Files[pristineE]; ok {
		t.Fatalf("the upgrade added an entry for %s", pristineE)
	}
	gen := make(map[string]manifest.FileEntry)
	for name, entry := range lock.Files {
		if strings.HasPrefix(entry.Template, "gen/") {
			gen[name] = entry
		}
	}
	return gen
}

func TestRunPristineResume(t *testing.T) {
	// The phase registry is global. These tests must remain serial.
	old := CurrentPhases()
	defer SetPhases(old)
	ctx := context.Background()
	SetPhases(pristinePhases(t, nil))
	r, root := pristineRunFixture(t, false)
	if err := r.Run(ctx, Options{To: "0.2.0", Yes: true}); err != nil {
		t.Fatal(err)
	}
	want := checkPristineLock(t, filepath.Join(root, ".spinup/upgrade/0.2.0"), true)
	for _, stop := range []string{"before", "gofix", "after", "verify", "conflicts"} {
		t.Run(stop, func(t *testing.T) {
			SetPhases(pristinePhases(t, map[string]bool{stop: true}))
			r, root := pristineRunFixture(t, stop == "conflicts")
			if err := r.Run(ctx, Options{To: "0.2.0", Yes: true}); err == nil {
				t.Fatal("the upgrade did not stop")
			}
			state, err := loadState(root)
			if err != nil {
				t.Fatal(err)
			}
			if stop != "before" && len(state.Pristine) != 3 {
				t.Fatalf("status %s: pristine set = %v", state.Status, state.Pristine)
			}
			if stop == "conflicts" {
				writePlanFile(t, state.Worktree, "file.txt", "resolved\n", 0644)
			}
			if err := r.Continue(ctx, Options{Yes: true}); err != nil {
				t.Fatal(err)
			}
			if got := checkPristineLock(t, state.Worktree, true); !maps.Equal(got, want) {
				t.Fatalf("lock after a stop = %+v, want %+v", got, want)
			}
		})
	}
}

// TestRunPristineOldState resumes a state file of an older CLI. It has no pristine field, so
// the refresh covers nothing, and the upgrade still finishes.
func TestRunPristineOldState(t *testing.T) {
	old := CurrentPhases()
	defer SetPhases(old)
	ctx := context.Background()
	SetPhases(pristinePhases(t, map[string]bool{"after": true}))
	r, root := pristineRunFixture(t, false)
	if err := r.Run(ctx, Options{To: "0.2.0", Yes: true}); err == nil {
		t.Fatal("the upgrade did not stop")
	}
	data, err := os.ReadFile(statePath(root))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["pristine"]; !ok {
		t.Fatalf("state has no pristine field: %s", data)
	}
	delete(raw, "pristine")
	if err := writeUpgradeJSON(statePath(root), raw); err != nil {
		t.Fatal(err)
	}
	if err := r.Continue(ctx, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath(root)); !os.IsNotExist(err) {
		t.Fatalf("state remains: %v", err)
	}
	work := filepath.Join(root, ".spinup/upgrade/0.2.0")
	checkPristineLock(t, work, false)
	lock, err := manifest.Load(filepath.Join(work, "spinup.lock"))
	if err != nil || lock.Files[pristineA] != genEntry("package a\n") {
		t.Fatalf("A entry = %+v, error = %v", lock.Files[pristineA], err)
	}
}

// TestRunPristineChain takes a new pristine set for each step of a chain.
func TestRunPristineChain(t *testing.T) {
	old := CurrentPhases()
	defer SetPhases(old)
	SetPhases(pristinePhases(t, map[string]bool{"verify": true}))
	r, root := pristineRunFixture(t, false)
	r.Source.(chainSource)["0.3.0"] = planVersion("0.3.0", planSpec{path: "file.txt", data: "third\n"})
	ctx := context.Background()
	// The first step stops in verify. The second step must still refresh A.
	if err := r.Run(ctx, Options{To: "0.3.0", Yes: true}); err == nil {
		t.Fatal("the upgrade did not stop")
	}
	if err := r.Continue(ctx, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, ".spinup/upgrade/0.3.0")
	checkPristineLock(t, work, true)
	data, err := os.ReadFile(filepath.Join(work, filepath.FromSlash(pristineA)))
	if err != nil || !strings.Contains(string(data), "// after 0.2.0\n") || !strings.Contains(string(data), "// after 0.3.0\n") {
		t.Fatalf("A = %s, error = %v", data, err)
	}
	// The lock commit of the first step also matches the file of that commit.
	commit := strings.TrimSpace(testGit(t, work, "rev-parse", ":/^spinup upgrade: lock 0.2.0"))
	first := testGit(t, work, "show", commit+":"+pristineA)
	lockData := testGit(t, work, "show", commit+":spinup.lock")
	var lock manifest.Lock
	if err := json.Unmarshal([]byte(lockData), &lock); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, "// after 0.2.0") || strings.Contains(first, "0.3.0") || lock.Files[pristineA].Hash != manifest.Hash([]byte(first)) {
		t.Fatalf("first step: A = %q, lock hash %s", first, lock.Files[pristineA].Hash)
	}
}
