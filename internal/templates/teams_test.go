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

// The module teams requires auth and needs the web app. Its pack has no question.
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

// teamsWebFiles are the web files of the module teams (ADR 0043 section 14.4).
var teamsWebFiles = []string{
	"web/src/lib/components/app/tenant-switcher.svelte",
	"web/src/lib/team.ts",
	"web/src/lib/team.test.ts",
	"web/src/routes/settings/team/+page.ts",
	"web/src/routes/settings/team/+page.svelte",
	"web/src/routes/invite/+page.ts",
	"web/src/routes/invite/+page.svelte",
}

const (
	userMenu    = "web/src/lib/components/app/user-menu.svelte"
	rootLayout  = "web/src/routes/+layout.svelte"
	rootLoad    = "web/src/routes/+layout.ts"
	teamPage    = "web/src/routes/settings/team/+page.svelte"
	invitePage  = "web/src/routes/invite/+page.svelte"
	inviteLoad  = "web/src/routes/invite/+page.ts"
	teamLibFile = "web/src/lib/team.ts"
)

func teamsWebRender(t *testing.T, modules string) fs.FS {
	t.Helper()
	packs := []string{"base", "api", "web", "ci", "auth"}
	for _, module := range []string{"mail", "teams"} {
		if slices.Contains(strings.Split(modules, ","), module) {
			packs = append(packs, module)
		}
	}
	return testutil.RenderPack(t, packs, webAppAnswers(modules))
}

// With the module teams off, the app has none of the web files, the layout names no switcher,
// and the user menu keeps the bytes of the file before it became a template (ADR 0043 section 14.5).
func TestTeamsWebOff(t *testing.T) {
	t.Parallel()
	want := shellEmbedGolden(t, "web-embed-auth", userMenu)
	for _, modules := range []string{"ci,auth", "ci,auth,mail"} {
		t.Run(modules, func(t *testing.T) {
			t.Parallel()
			fsys := teamsWebRender(t, modules)
			for _, name := range teamsWebFiles {
				if _, err := fs.Stat(fsys, name); err == nil {
					t.Errorf("%s renders with the module teams off", name)
				}
			}
			if got := read(t, fsys, userMenu); got != want {
				t.Errorf("%s differs from the web-embed-auth golden tree:\n%s", userMenu, got)
			}
			for _, name := range []string{rootLayout, rootLoad} {
				data := read(t, fsys, name)
				for _, unwanted := range []string{"TenantSwitcher", "tenant-switcher", "#lib/team.js", "followInviteVisit"} {
					if strings.Contains(data, unwanted) {
						t.Errorf("%s has %q with the module teams off", name, unwanted)
					}
				}
			}
		})
	}
}

// With the module teams on, each web file renders with the same bytes with and without mail, and
// the user menu holds the switcher (ADR 0043 section 14.4).
func TestTeamsWebOn(t *testing.T) {
	t.Parallel()
	plain := teamsWebRender(t, "ci,auth,teams")
	mailed := teamsWebRender(t, "ci,auth,mail,teams")
	for _, name := range teamsWebFiles {
		if got, want := read(t, mailed, name), read(t, plain, name); got != want {
			t.Errorf("%s differs with the mail module", name)
		}
	}
	for _, fsys := range []fs.FS{plain, mailed} {
		menu := read(t, fsys, userMenu)
		for _, want := range []string{"import TenantSwitcher from '#lib/components/app/tenant-switcher.svelte';", "<TenantSwitcher />"} {
			if !strings.Contains(menu, want) {
				t.Errorf("%s lacks %q", userMenu, want)
			}
		}
		// The root load takes an invitation token before the router reads the address, and the
		// layout ends the visit of /invite after each navigation.
		if load := read(t, fsys, rootLoad); !strings.Contains(load, "import '#lib/team.js';") {
			t.Errorf("%s does not import #lib/team.js", rootLoad)
		}
		layout := read(t, fsys, rootLayout)
		for _, want := range []string{"import { followInviteVisit } from '#lib/team.js';", "afterNavigate(() => followInviteVisit());"} {
			if !strings.Contains(layout, want) {
				t.Errorf("%s lacks %q", rootLayout, want)
			}
		}
	}
	// The mail module keeps the reset visit next to the invitation visit.
	if layout := read(t, mailed, rootLayout); !strings.Contains(layout, "afterNavigate(() => followResetVisit());") {
		t.Errorf("%s with mail lacks the reset visit", rootLayout)
	}

	switcher := read(t, plain, "web/src/lib/components/app/tenant-switcher.svelte")
	for _, want := range []string{
		"session.data.tenants",
		"switchTenant(globalThis.fetch, id)",
		"choose(event, tenant.id)",
		"announceSessionChange();",
		"{tenant.role}",
		`href="/settings/team"`,
		"{#if tenants.length > 1}",
		`role="alert"`,
	} {
		if !strings.Contains(switcher, want) {
			t.Errorf("tenant-switcher.svelte lacks %q", want)
		}
	}

	// The team page reads the guard and the controls from GET /api/tenant/members, not from a
	// generated file.
	load := read(t, plain, "web/src/routes/settings/team/+page.ts")
	for _, want := range []string{"requireUser(user, url);", "depends(TEAM_DEP);", "await listMembers(fetch)"} {
		if !strings.Contains(load, want) {
			t.Errorf("settings/team/+page.ts lacks %q", want)
		}
	}
	page := read(t, plain, teamPage)
	for _, want := range []string{
		"const view = $derived(teamView(data.team));",
		"{#if view.manage}",
		"{#if view.invitations}",
		"{#if view.inviteForm}",
		"{:else if view.noMail}",
		"{#each data.team.roles as option (option)}",
		"removeMember(fetch, member.user_id)",
		"leaveSession(home);",
		"renameTenant(fetch,",
		"setMemberRole(fetch,",
		"invite(fetch,",
		"deleteInvitation(fetch,",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("%s lacks %q", teamPage, want)
		}
	}
	for _, unwanted := range []string{"adminRole", "roles.gen", "flags.gen", "apikeys.gen"} {
		if strings.Contains(page, unwanted) || strings.Contains(load, unwanted) {
			t.Errorf("the team page reads %q", unwanted)
		}
	}
	lib := read(t, plain, teamLibFile)
	if !strings.Contains(lib, "this app sends no invitation mail") {
		t.Errorf("%s has no line for an app with no invitation mail", teamLibFile)
	}

	// The invitation page reads the token from the fragment and keeps it in memory only.
	inviteLoadSrc := read(t, plain, inviteLoad)
	for _, want := range []string{"depends(INVITE_TOKEN_DEP);", "const token = takeInviteToken();", "lookupInvitation(fetch, token)"} {
		if !strings.Contains(inviteLoadSrc, want) {
			t.Errorf("%s lacks %q", inviteLoad, want)
		}
	}
	invite := read(t, plain, invitePage)
	for _, want := range []string{
		"inviteState(",
		"acceptInvitation(fetch, token",
		"leaveSession(home);",
		`href="/login?redirectTo=%2Finvite"`,
		"open the link in the mail again",
		"void signOut()",
		`<meta name="referrer" content="no-referrer" />`,
	} {
		if !strings.Contains(invite, want) {
			t.Errorf("%s lacks %q", invitePage, want)
		}
	}
	for _, name := range teamsWebFiles {
		if strings.HasSuffix(name, ".test.ts") {
			continue
		}
		for i, line := range strings.Split(read(t, plain, name), "\n") {
			lower := strings.ToLower(line)
			if !strings.Contains(lower, "token") {
				continue
			}
			for _, unwanted := range []string{"localstorage", "sessionstorage", "searchparams", "?token", "&token"} {
				if strings.Contains(lower, unwanted) {
					t.Errorf("%s:%d puts the token into %s: %s", name, i+1, unwanted, strings.TrimSpace(line))
				}
			}
		}
	}
}

// Each web entry of the teams pack has no condition. A route file is scaffold, and a file under
// web/src/lib/ is managed (ADR 0043 section 14.4).
func TestTeamsWebPackEntries(t *testing.T) {
	t.Parallel()
	p, err := templates.Load(templates.Embedded(), "teams")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range p.Files {
		seen[f.Path] = true
		if f.When != "" {
			t.Errorf("%s: when %q, want none", f.Path, f.When)
		}
		want := "scaffold"
		if strings.HasPrefix(f.Path, "web/src/lib/") {
			want = "managed"
		}
		if f.Class != want {
			t.Errorf("%s: class %q, want %q", f.Path, f.Class, want)
		}
	}
	for _, name := range teamsWebFiles {
		if !seen[name] {
			t.Errorf("the teams pack has no entry for %s", name)
		}
	}
	if len(seen) != len(teamsWebFiles) {
		t.Errorf("the teams pack has %d entries, want %d", len(seen), len(teamsWebFiles))
	}
}
