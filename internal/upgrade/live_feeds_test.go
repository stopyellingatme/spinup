package upgrade

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// liveFeedTemplate is the pack template of feeds_gen.go at version. Each version has
// other bytes, so a test sees which version an upgrade wrote.
func liveFeedTemplate(t *testing.T, version string) []byte {
	t.Helper()
	empty, err := livegen.RenderGenerated(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte("// Template "+version+".\n"), empty.Data...)
}

// liveFeedFixture makes an app with the live pack. With feed set, the app has one feed
// that it does not record in the lock, and feeds_gen.go registers the feed. The lock
// records the hash of the generator output and keeps the pack template, as spinup g
// live does (gen.Output.Edits).
func liveFeedFixture(t *testing.T, feed bool) (*Runner, string) {
	t.Helper()
	r, root := runFixture(t, false)
	for _, version := range r.Source.(chainSource) {
		files := version.Packs.(fstest.MapFS)
		files["live/pack.toml"] = &fstest.MapFile{Data: []byte("name='live'\n[[files]]\npath='" + livegen.GeneratedPath + "'\nsource='feeds.go'\nclass='managed'\n")}
		files["live/feeds.go"] = &fstest.MapFile{Data: liveFeedTemplate(t, version.Version)}
	}
	lock, err := r.lock()
	if err != nil {
		t.Fatal(err)
	}
	lock.Packs = append(lock.Packs, "live")
	rendered, err := Render(r.Source.(chainSource)["0.1.0"], lock.Packs, lock.Answers)
	if err != nil {
		t.Fatal(err)
	}
	pack, _ := rendered.Get(livegen.GeneratedPath)
	data := pack.Data
	if feed {
		writePlanFile(t, root, livegen.Dir+"/faqs.go", "package live\n\n// spinup:live-feed faqs registerFaqsFeed\nfunc registerFaqsFeed() {}\n", 0644)
		generated, err := livegen.RenderGenerated(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		data = generated.Data
	}
	writePlanFile(t, root, livegen.GeneratedPath, string(data), 0644)
	lock.Files[livegen.GeneratedPath] = manifest.FileEntry{Class: manifest.Managed, Template: pack.Template, Hash: manifest.Hash(data), Mode: "0644"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "add", ".")
	testGit(t, root, "commit", "-m", "Add the live pack")
	return r, root
}

// TestUpgradeKeepsLiveFeeds proves that an upgrade renders feeds_gen.go from the feed
// markers of the app and does not write the empty pack template over it.
func TestUpgradeKeepsLiveFeeds(t *testing.T) {
	t.Parallel()
	r, root := liveFeedFixture(t, true)
	original, err := os.ReadFile(filepath.Join(root, livegen.GeneratedPath))
	if err != nil {
		t.Fatal(err)
	}
	report, err := r.Plan(t.Context(), Options{To: "0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range report.Steps[0].Files {
		if file.Path == livegen.GeneratedPath && file.Action != ActionUnchanged {
			t.Errorf("preview: action=%s reason=%q, want unchanged", file.Action, file.Reason)
		}
	}
	if err := r.Run(t.Context(), Options{To: "0.2.0", Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, ".spinup/upgrade/0.2.0")
	got, err := os.ReadFile(filepath.Join(work, livegen.GeneratedPath))
	if err != nil || !bytes.Equal(got, original) || !bytes.Contains(got, []byte("registerFaqsFeed(mux, h, d)")) {
		t.Fatalf("feeds_gen.go=%s err=%v", got, err)
	}
	lock, err := manifest.Load(filepath.Join(work, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if lock.Files[livegen.GeneratedPath].Hash != manifest.Hash(got) {
		t.Errorf("lock entry=%+v", lock.Files[livegen.GeneratedPath])
	}
}

// TestUpgradeLiveWithoutFeedsFollowsTemplate proves that a file with no feed that the
// owner never changed still follows the pack template.
func TestUpgradeLiveWithoutFeedsFollowsTemplate(t *testing.T) {
	t.Parallel()
	r, root := liveFeedFixture(t, false)
	if err := r.Run(t.Context(), Options{To: "0.2.0", Yes: true, NoVerify: true}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, ".spinup/upgrade/0.2.0")
	got, err := os.ReadFile(filepath.Join(work, livegen.GeneratedPath))
	if err != nil || !bytes.Equal(got, liveFeedTemplate(t, "0.2.0")) {
		t.Fatalf("feeds_gen.go=%s err=%v", got, err)
	}
}

// TestUpgradeLiveFeedsOwnerEdit proves that an owner edit of feeds_gen.go stops the
// upgrade with a conflict that names the generator.
func TestUpgradeLiveFeedsOwnerEdit(t *testing.T) {
	t.Parallel()
	r, root := liveFeedFixture(t, true)
	data, err := os.ReadFile(filepath.Join(root, livegen.GeneratedPath))
	if err != nil {
		t.Fatal(err)
	}
	owner := string(data) + "// Owner edit.\n"
	writePlanFile(t, root, livegen.GeneratedPath, owner, 0644)
	testGit(t, root, "commit", "-am", "Edit the feeds file")
	err = r.Run(t.Context(), Options{To: "0.2.0", Yes: true, NoVerify: true})
	var rendered bytes.Buffer
	ui.New(nil, nil, &rendered, ui.Options{}).RenderError(err)
	if ui.ExitCode(err) != ui.ExitConflicts || !strings.Contains(rendered.String(), "spinup g live <resource> --force") {
		t.Fatalf("error=%v output=%s", err, &rendered)
	}
	got, err := os.ReadFile(filepath.Join(root, ".spinup/upgrade/0.2.0", livegen.GeneratedPath))
	if err != nil || string(got) != owner {
		t.Fatalf("feeds_gen.go=%s err=%v", got, err)
	}
}
