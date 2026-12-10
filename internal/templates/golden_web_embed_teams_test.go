package templates_test

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// embedTeamsPacks is the pack selection of the golden row web-embed-teams (ADR 0043 section 14).
var embedTeamsPacks = []string{"base", "api", "web", "ci", "auth", "mail", "teams"}

// embedTeamsGoldenFiles are the web files of the module teams, the user menu with the switcher,
// the root layout, and the team routes of the API.
var embedTeamsGoldenFiles = append(append([]string{}, teamsWebFiles...),
	"web/src/lib/components/app/user-menu.svelte",
	"web/src/routes/+layout.svelte",
	"api/cmd/api/teams.go",
)

func TestGoldenWebEmbedTeams(t *testing.T) {
	t.Parallel()
	const name = "web-embed-teams"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	render := func() (fs.FS, error) {
		all := testutil.RenderPack(t, embedTeamsPacks, webAppAnswers("ci,auth,mail,teams"))
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range embedTeamsGoldenFiles {
			data, err := fs.ReadFile(all, file)
			if err != nil {
				return nil, err
			}
			selected[file] = &fstest.MapFile{Data: data, Mode: 0o644}
		}
		return selected, nil
	}
	files, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, name, files)
	testutil.Deterministic(t, render)
}
