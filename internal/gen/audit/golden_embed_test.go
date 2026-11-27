package audit

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestGoldenGenAuditEmbed(t *testing.T) {
	t.Parallel()
	const name = "gen-audit-embed"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	root := fixtureWithMode(t, "embed")
	render := func() (fs.FS, error) {
		out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"note"}, Flags: flags(t)})
		if err != nil {
			return nil, err
		}
		return out.Plan.FS(), nil
	}
	got, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, name, got)
	testutil.Deterministic(t, render)
}
