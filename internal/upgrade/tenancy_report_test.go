package upgrade

import (
	"bytes"
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/templates"
)

// tenancyFixture makes a git project with the auth module at the version just below
// migrate.TenancySince. It has no app table, so 0009_tenancy writes nothing, and
// 0010_tenancy_report reports the stop and the operators.
func tenancyFixture(t *testing.T) *Runner {
	t.Helper()
	prefix, number, ok := strings.Cut(migrate.TenancySince, "alpha.")
	n, err := strconv.Atoi(number)
	if !ok || err != nil || n < 1 {
		t.Fatalf("TenancySince %q has no alpha number", migrate.TenancySince)
	}
	before := prefix + "alpha." + strconv.Itoa(n-1)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	testGit(t, root, "init")
	testGit(t, root, "config", "user.name", "Spinup Test")
	testGit(t, root, "config", "user.email", "test@example.com")
	writePlanFile(t, root, ".gitignore", ".spinup/\n", 0o644)
	writePlanFile(t, root, "file.txt", "old\n", 0o644)
	writePlanFile(t, root, "spinup.toml", "[app]\nname = \"demo\"\n\n[auth]\nroles = [\"owner\", \"member\"]\nadmin_role = \"owner\"\ndefault_role = \"member\"\n", 0o644)
	lock := planLock("old\n", "scaffold")
	lock.TemplateVersion = before
	lock.MinCLI = "0.0.0"
	lock.Packs = append(lock.Packs, "auth")
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "add", ".")
	testGit(t, root, "commit", "-m", "old app")
	// Each version has an empty auth pack, so the lock can name the module.
	withAuth := func(v *templates.Version) *templates.Version {
		v.Packs.(fstest.MapFS)["auth/pack.toml"] = &fstest.MapFile{Data: []byte("name = 'auth'\n")}
		return v
	}
	source := chainSource{
		before:               withAuth(planVersion(before, planSpec{path: "file.txt", data: "old\n"})),
		migrate.TenancySince: withAuth(planVersion(migrate.TenancySince, planSpec{path: "file.txt", data: "new\n"})),
	}
	return &Runner{Root: root, Source: source, Merger: &planMerger{}, Exec: exec.OSRunner{}, Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}, CLIVersion: "dev"}
}

// TestTenancyReportPreview checks that the preview before the confirmation hides the manual
// steps of 0010_tenancy_report, because its Apply prints them after the merge, and that
// spinup upgrade --plan shows them.
func TestTenancyReportPreview(t *testing.T) {
	t.Parallel()
	const prefix = "Migration " + migrate.TenancyReportID + ": "
	stop := "Manual step: stop the app for the deploy of this release"
	operators := "SELECT email FROM users WHERE role = 'owner' ORDER BY email;"

	r := tenancyFixture(t)
	if _, err := r.Plan(context.Background(), Options{To: migrate.TenancySince}); err != nil {
		t.Fatal(err)
	}
	planned := r.Out.(*bytes.Buffer).String()
	for _, want := range []string{prefix + "api/db/kit: " + stop, operators} {
		if !strings.Contains(planned, want) {
			t.Fatalf("spinup upgrade --plan does not show %q:\n%s", want, planned)
		}
	}

	// The run stops at the confirmation, because no terminal answers it. The preview has run.
	r = tenancyFixture(t)
	err := r.Run(context.Background(), Options{To: migrate.TenancySince})
	if err == nil || !strings.Contains(err.Error(), "confirmation requires a terminal") {
		t.Fatalf("Run = %v, want the confirmation error", err)
	}
	preview := r.Out.(*bytes.Buffer).String()
	if !strings.Contains(preview, "Upgrade ") || strings.Contains(preview, prefix) || strings.Contains(preview, "Manual step: ") {
		t.Fatalf("the preview shows the manual steps of %s:\n%s", migrate.TenancyReportID, preview)
	}
}
