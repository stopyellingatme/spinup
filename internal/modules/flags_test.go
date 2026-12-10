package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectFlags(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"flags"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "auth,flags" || strings.Join(got.Required, ",") != "auth" {
		t.Fatalf("selection=%+v", got)
	}
	lock.Packs = []string{"base", "api"}
	if _, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"flags"}}); err == nil || !strings.Contains(err.Error(), "API-only") {
		t.Fatalf("error=%v", err)
	}
}

func TestFlagsNextSteps(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"Next: declare a flag in spinup.toml, for example:\n [flags.new_checkout]\n description = \"The new checkout flow\"\n public = true\n",
		`appflags "<module>/api/internal/flags"`,
		"flags.NewStore(pool, flagsProvider, roles.Set), and call flagStore.Start(ctx, refresh). See docs/build/flags.md.",
		`app.WithMiddleware(flagsProvider.Middleware()),`,
		`app.WithRoutes(flagStore.Routes(authn)),`,
		`app.WithCommand("flags", flagStore.Command()),`,
		`app.WithReadiness("flags", flagStore.Ready),`,
		`app.WithShutdown(flagStore.Close),`,
		"web/src/lib/session.svelte.ts", "GET /api/flags", "/admin/flags",
		"Next: run spinup doctor and inspect the flags-drift and flags-wired checks.\n",
	} {
		if !strings.Contains(FlagsNextSteps(), want) {
			t.Errorf("missing %q", want)
		}
	}
}

// The admin link shows for an operator, not for a role (ADR 0043 section 14.3).
func TestFlagsNextStepsOperatorLink(t *testing.T) {
	t.Parallel()
	steps := FlagsNextSteps()
	if !strings.Contains(steps, "(/admin/flags) to UserMenu for an operator (data.user.operator).") {
		t.Errorf("the steps do not show the admin link for an operator:\n%s", steps)
	}
	if strings.Contains(steps, "admin role") {
		t.Errorf("the steps name the admin role for the admin link:\n%s", steps)
	}
}

func TestFlagsNextStepsNoServerFiles(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{"hooks.server.ts", "+layout.server.ts", "Locals"} {
		if strings.Contains(FlagsNextSteps(), absent) {
			t.Errorf("advice names the removed server file %q", absent)
		}
	}
}
