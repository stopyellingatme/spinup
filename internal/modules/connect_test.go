package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectConnect(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"connect"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "auth,connect" || strings.Join(got.Required, ",") != "auth" {
		t.Fatalf("selection=%+v", got)
	}
	if embedPageSources["connect"] != "embed/routes/settings/connections/+page.ts" {
		t.Errorf("the embed page of connect is %q", embedPageSources["connect"])
	}
}

func TestConnectNextSteps(t *testing.T) {
	t.Parallel()
	steps := ConnectNextSteps()
	// The steps start with the review rule of ADR 0044 section 11.5. Only the API main.go gets wiring.
	first, _, _ := strings.Cut(steps, "\n")
	for _, want := range []string{"api/cmd/api/main.go", "only what is missing"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line %q has no %q", first, want)
		}
	}
	if strings.Contains(steps, "api/cmd/worker/main.go") {
		t.Error("the steps name the worker main.go, which gets no wiring")
	}
	for _, want := range []string{
		`appconnect "<module>/api/internal/connect"`,
		`kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"`,
		`"github.com/stopyellingatme/spinup/kit/crypt"`,
		"var cryptEnv crypt.Env",
		"config.Load(&cryptEnv)",
		"keys, err := crypt.Load(cfg, cryptEnv)",
		"errors.Is(err, crypt.ErrNoKeys)",
		"connectProviders, err := appconnect.Providers(cfg)",
		"kitconnect.New(pool, keys, connectProviders,",
		"kitconnect.WithPublicOrigin(web.PublicOrigin),",
		"kitconnect.WithRoles(roles.Set),",
		"kitconnect.WithLogger(slog.Default()),",
		"kitconnect.WithAudit()",
		"app.WithRoutes(connectSvc.Routes(authn)),",
		`app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),`,
		"kitconnect.SessionPrefix",
		"apikeys.WithSessionOnly",
		"DATA_KEYS",
		"openssl rand -base64 32",
		"api/internal/connect/connect.go",
		"spinup db migrate",
		"00020_connect.sql",
		"spinup doctor",
		"connect-wired",
		render.DocsBase + "build/connected-accounts.md",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The owner reviews the merge. The steps never ask for a paste with no check, and they do not
	// say that module add leaves main.go alone.
	for _, gone := range []string{"paste", "Paste", "does not change main.go", "leaves main.go"} {
		if strings.Contains(steps, gone) {
			t.Errorf("the next steps hold %q", gone)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(steps, "\n"), "\n") {
		if !strings.HasPrefix(line, "Next: ") && !strings.HasPrefix(line, " ") {
			t.Errorf("the line %q is not a Next: line or an indented line", line)
		}
	}
}
