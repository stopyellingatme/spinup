package templates_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/modules"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

var invitationTemplates = []string{
	"api/internal/mail/templates/invitation.subject.tmpl",
	"api/internal/mail/templates/invitation.txt.tmpl",
	"api/internal/mail/templates/invitation.html.tmpl",
}

const (
	teamsGo        = "api/cmd/api/teams.go"
	invitationsSQL = "api/db/kit/00018_invitations.sql"
)

// The team routes and kit migration 00018 render in each app with auth, with the
// module teams on and off. The mailer options need both mail and teams (ADR 0043 section 13.2).
func TestTeamsRender(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		modules     string
		mail, teams bool
	}{
		{"auth", false, false},
		{"auth,teams", false, true},
		{"auth,mail", true, false},
		{"auth,mail,teams", true, true},
	} {
		t.Run(tc.modules, func(t *testing.T) {
			t.Parallel()
			packs := []string{"base", "api", "web", "auth"}
			if tc.mail {
				packs = append(packs, "mail")
			}
			if tc.teams {
				packs = append(packs, "teams")
			}
			fsys := testutil.RenderPack(t, packs, webAppAnswers(tc.modules))
			for _, path := range []string{teamsGo, invitationsSQL} {
				if _, err := fs.Stat(fsys, path); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
			}
			for _, path := range invitationTemplates {
				if _, err := fs.Stat(fsys, path); (err == nil) != tc.mail {
					t.Errorf("%s with mail=%v: %v", path, tc.mail, err)
				}
			}
			src := read(t, fsys, teamsGo)
			if _, err := parser.ParseFile(token.NewFileSet(), teamsGo, src, 0); err != nil {
				t.Fatalf("%s does not parse: %v\n%s", teamsGo, err, src)
			}
			main := read(t, fsys, "api/cmd/api/main.go")
			if !strings.Contains(main, "app.WithRoutes(tenantRoutes)") {
				t.Error("main.go does not register the team routes")
			}
			withMailer := tc.mail && tc.teams
			for _, option := range []string{"auth.WithTeamMailer(m)", "auth.WithTeamFrom(m.From)", `"/invite"`, "auth.WithInviteTemplates(mailapp.Templates)"} {
				if strings.Contains(src, option) != withMailer {
					t.Errorf("teams.go has %s = %v, want %v:\n%s", option, !withMailer, withMailer, src)
				}
			}
			call, plain := "teamRoutes(authn, mailers, web.PublicOrigin)", "teamRoutes(authn)"
			if !withMailer {
				call, plain = plain, call
				if !strings.Contains(src, "a.TeamRoutes(teams)") {
					t.Errorf("teams.go does not call TeamRoutes with no option:\n%s", src)
				}
			}
			if !strings.Contains(main, call) || strings.Contains(main, plain) {
				t.Errorf("main.go does not call %s", call)
			}
		})
	}
	// An app with no auth module has none of the files, and main.go has no team routes.
	fsys := testutil.RenderPack(t, []string{"base", "api", "mail"}, map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "mail"})
	for _, path := range append([]string{teamsGo, invitationsSQL}, invitationTemplates...) {
		if _, err := fs.Stat(fsys, path); err == nil {
			t.Errorf("%s renders with no auth module", path)
		}
	}
	if strings.Contains(read(t, fsys, "api/cmd/api/main.go"), "teamRoutes") {
		t.Error("main.go with no auth module calls teamRoutes")
	}
}

func read(t *testing.T, fsys fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The entries of pack.d/teams.toml of the auth pack: teams.go is managed, the
// migration and the three templates are seed, and the templates need mail.
func TestTeamsPackClasses(t *testing.T) {
	t.Parallel()
	p, err := templates.Load(templates.Embedded(), "auth")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{teamsGo: "managed", invitationsSQL: "seed"}
	for _, path := range invitationTemplates {
		want[path] = "seed"
	}
	for _, f := range p.Files {
		class, ok := want[f.Path]
		if !ok {
			continue
		}
		delete(want, f.Path)
		if f.Class != class {
			t.Errorf("%s: class %q, want %q", f.Path, f.Class, class)
		}
		wantWhen := ""
		if slices.Contains(invitationTemplates, f.Path) {
			wantWhen = "modules contains 'mail'"
		}
		if f.When != wantWhen {
			t.Errorf("%s: when %q, want %q", f.Path, f.When, wantWhen)
		}
	}
	if len(want) != 0 {
		t.Errorf("the auth pack has no entry for %v", want)
	}
}

// The module teams requires auth and needs the web app. Its pack has no file yet.
func TestTeamsModule(t *testing.T) {
	t.Parallel()
	m, ok := modules.Get("teams")
	if !ok || !slices.Equal(m.Requires, []string{"auth"}) || !m.NeedsWeb || m.Description == "" {
		t.Fatalf("modules.Get(teams) = %+v, %v", m, ok)
	}
	p, err := templates.Load(templates.Embedded(), "teams")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range p.Questions {
		t.Errorf("the teams pack has the question %q, want none (ADR 0043 section 13.1)", q.Key)
	}
}
