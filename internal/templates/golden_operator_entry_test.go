package templates_test

import (
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// Keep comparisons for the changed scaffolds under the golden test gate.
// The module absence tests still check for unwanted wiring in each render.
func TestGoldenOperatorScaffolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, modules string
		packs, files  []string
	}{
		{"api", "", []string{"base", "api"}, []string{"api/cmd/api/main.go"}},
		{"auth", "ci,auth", []string{"base", "api", "web", "auth"}, []string{"api/cmd/api/main.go"}},
		{"billing", "auth,jobs,billing", []string{"base", "api", "web", "deploy", "auth", "jobs", "billing"}, []string{"api/cmd/api/main.go", "web/src/routes/+layout.svelte"}},
		{"sms", smsModules, smsPacks, []string{"api/cmd/api/main.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := testutil.RenderPack(t, tc.packs, webAppAnswers(tc.modules))
			for _, name := range tc.files {
				if got, want := embedFile(t, tree, name), shellEmbedGolden(t, tc.name, name); got != want {
					t.Errorf("%s differs from the golden tree %s", name, tc.name)
				}
			}
		})
	}
}
