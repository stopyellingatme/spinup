package upgrade

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
)

const (
	pristineWorkspace = "allowBuilds:\n  esbuild: true\n"
	editedWorkspace   = "allowBuilds:\n  esbuild: true\noverrides:\n  \"lodash@<4.17.21\": 4.17.21\n"
)

// removeNodeBefore returns the version just below migrate.RemoveNodeSince.
func removeNodeBefore(t *testing.T) string {
	t.Helper()
	prefix, number, ok := strings.Cut(migrate.RemoveNodeSince, "alpha.")
	n, err := strconv.Atoi(number)
	if !ok || err != nil || n < 1 {
		t.Fatalf("RemoveNodeSince %q has no alpha number", migrate.RemoveNodeSince)
	}
	return prefix + "alpha." + strconv.Itoa(n-1)
}

// removeNodeFixture makes a git project at the version before the cut. Its lock tracks
// web/pnpm-workspace.yaml as the old web pack did (class managed, the hash of the pristine
// file). workspace is the file on disk. extra holds files that the lock does not track.
func removeNodeFixture(t *testing.T, workspace string, extra map[string]string) (*Runner, string) {
	t.Helper()
	before := removeNodeBefore(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	testGit(t, root, "init")
	testGit(t, root, "config", "user.name", "Spinup Test")
	testGit(t, root, "config", "user.email", "test@example.com")
	writePlanFile(t, root, ".gitignore", ".spinup/\n", 0o644)
	writePlanFile(t, root, "file.txt", "old\n", 0o644)
	writePlanFile(t, root, "web/pnpm-workspace.yaml", workspace, 0o644)
	for name, data := range extra {
		writePlanFile(t, root, name, data, 0o644)
	}
	lock := planLock("old\n", "scaffold")
	lock.TemplateVersion = before
	lock.MinCLI = "0.0.0"
	lock.Files["web/pnpm-workspace.yaml"] = manifest.FileEntry{Class: manifest.Managed, Template: "web/files/web/pnpm-workspace.yaml", Hash: manifest.Hash([]byte(pristineWorkspace)), Mode: "0644"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "add", ".")
	testGit(t, root, "commit", "-m", "old app")
	source := chainSource{
		before:                  planVersion(before, planSpec{path: "file.txt", data: "old\n"}),
		migrate.RemoveNodeSince: planVersion(migrate.RemoveNodeSince, planSpec{path: "file.txt", data: "new\n"}),
	}
	return &Runner{Root: root, Source: source, Merger: &planMerger{}, Exec: exec.OSRunner{}, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}, CLIVersion: "dev"}, root
}

// previewMoves returns the moves of 0008 that the preview printed, as from and to paths.
func previewMoves(out string) map[string]string {
	moves := map[string]string{}
	prefix := "Migration " + migrate.RemoveNodeReportID + ": "
	for line := range strings.SplitSeq(out, "\n") {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		_, desc, _ := strings.Cut(rest, ": ")
		if move, ok := strings.CutPrefix(desc, "move "); ok {
			from, to, _ := strings.Cut(move, " to ")
			moves[from] = to
		}
	}
	return moves
}

// movedFiles lists the files under web/node-removed/ of dir.
func movedFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	base := filepath.Join(dir, "web", "node-removed")
	err := filepath.WalkDir(base, func(name string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, name)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

// TestPreviewShowsNodeReportMoves proves review finding 2: the upgrade preview shows each move
// of 0008, also for server files that the lock does not track, and the run moves the same paths.
func TestPreviewShowsNodeReportMoves(t *testing.T) {
	t.Parallel()
	untracked := map[string]string{
		"web/src/routes/api/x/+server.ts":      "export const GET = () => new Response('x');\n",
		"web/src/lib/server/y.ts":              "export const y = 'server only';\n",
		"web/node-removed/src/lib/server/y.ts": "an earlier move\n",
	}
	r, root := removeNodeFixture(t, editedWorkspace, untracked)
	if _, err := r.Plan(context.Background(), Options{To: migrate.RemoveNodeSince}); err != nil {
		t.Fatal(err)
	}
	planned := previewMoves(r.Out.(*bytes.Buffer).String())
	want := map[string]string{
		"web/pnpm-workspace.yaml":         "web/node-removed/pnpm-workspace.yaml",
		"web/src/lib/server/y.ts":         "web/node-removed/src/lib/server/y.ts.1",
		"web/src/routes/api/x/+server.ts": "web/node-removed/src/routes/api/x/+server.ts",
	}
	if len(planned) != len(want) {
		t.Fatalf("preview moves = %v, want %v\noutput:\n%s", planned, want, r.Out)
	}
	for from, to := range want {
		if planned[from] != to {
			t.Fatalf("preview moves %s to %q, want %q\noutput:\n%s", from, planned[from], to, r.Out)
		}
	}
	if got := testGit(t, root, "status", "--porcelain"); got != "" {
		t.Fatalf("the preview changed the project: %s", got)
	}

	if err := r.Run(context.Background(), Options{To: migrate.RemoveNodeSince, Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, ".spinup", "upgrade", migrate.RemoveNodeSince)
	wantFiles := []string{"web/node-removed/src/lib/server/y.ts"}
	for from, to := range planned {
		if _, err := os.Stat(filepath.Join(work, filepath.FromSlash(from))); !os.IsNotExist(err) {
			t.Fatalf("the run left %s: %v", from, err)
		}
		wantFiles = append(wantFiles, to)
	}
	slices.Sort(wantFiles)
	if got := movedFiles(t, work); !slices.Equal(got, wantFiles) {
		t.Fatalf("the run moved %q, the preview named %q", got, wantFiles)
	}
	data, err := os.ReadFile(filepath.Join(work, "web", "node-removed", "pnpm-workspace.yaml"))
	if err != nil || string(data) != editedWorkspace {
		t.Fatalf("moved workspace = %q, %v", data, err)
	}
	lock, err := manifest.Load(filepath.Join(work, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lock.Files["web/pnpm-workspace.yaml"]; ok || slices.Contains(lock.Orphans, "web/pnpm-workspace.yaml") {
		t.Fatalf("the lock still names web/pnpm-workspace.yaml: orphans %v", lock.Orphans)
	}
}

// TestRemoveNodePristineWorkspace proves review finding 1 for a pristine file: the engine
// deletes it, 0008 moves nothing, and the lock has no entry and no orphan for it.
func TestRemoveNodePristineWorkspace(t *testing.T) {
	t.Parallel()
	r, root := removeNodeFixture(t, pristineWorkspace, nil)
	if _, err := r.Plan(context.Background(), Options{To: migrate.RemoveNodeSince}); err != nil {
		t.Fatal(err)
	}
	if moves := previewMoves(r.Out.(*bytes.Buffer).String()); len(moves) != 0 {
		t.Fatalf("preview moves = %v, want none", moves)
	}
	if err := r.Run(context.Background(), Options{To: migrate.RemoveNodeSince, Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, ".spinup", "upgrade", migrate.RemoveNodeSince)
	if _, err := os.Stat(filepath.Join(work, "web", "pnpm-workspace.yaml")); !os.IsNotExist(err) {
		t.Fatalf("the engine kept the pristine web/pnpm-workspace.yaml: %v", err)
	}
	if got := movedFiles(t, work); len(got) != 0 {
		t.Fatalf("0008 moved %q", got)
	}
	lock, err := manifest.Load(filepath.Join(work, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lock.Files["web/pnpm-workspace.yaml"]; ok || slices.Contains(lock.Orphans, "web/pnpm-workspace.yaml") {
		t.Fatalf("the lock still names web/pnpm-workspace.yaml: orphans %v", lock.Orphans)
	}
}
