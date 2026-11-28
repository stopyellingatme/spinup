package pg

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
)

// TestUpgradeServicesHaveNoWeb checks that the upgrade names no web service, also for an app
// with the web pack. The api serves the SPA, and the Compose has no web (ADR 0041 §9).
func TestUpgradeServicesHaveNoWeb(t *testing.T) {
	t.Parallel()
	for _, web := range []bool{false, true} {
		t.Run(map[bool]string{false: "API only", true: "web pack"}[web], func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			lock := manifest.New()
			lock.Packs = []string{"base", "api"}
			if web {
				lock.Packs = append(lock.Packs, "web")
			}
			if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			cfg := &project.Config{Modules: []string{"ci", "deploy"}}
			cfg.App.Name = "todo"
			u := &upgrade{root: root, cfg: cfg, o: Options{Major: true, To: 18, Out: &out}}
			if got := u.serviceText(); got != "api" {
				t.Fatalf("serviceText = %q, want api", got)
			}
			u.plan()
			if !strings.Contains(out.String(), "Plan: Stop api of both colors") || strings.Contains(out.String(), "web") {
				t.Fatalf("plan:\n%s", out.String())
			}
		})
	}
}
