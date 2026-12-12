package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectWebhooks(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"webhooks"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "auth,jobs,webhooks" || strings.Join(got.Required, ",") != "auth,jobs" {
		t.Fatalf("selection=%+v", got)
	}
	if embedPageSources["webhooks"] != "embed/routes/admin/webhooks/+page.ts" {
		t.Errorf("the embed page of webhooks is %q", embedPageSources["webhooks"])
	}
}

func TestWebhooksNextSteps(t *testing.T) {
	t.Parallel()
	steps := WebhooksNextSteps()
	// The steps start with the review rule of ADR 0044 section 11.5.
	first, _, _ := strings.Cut(steps, "\n")
	for _, want := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go", "only what is missing"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line %q has no %q", first, want)
		}
	}
	for _, want := range []string{
		`appwebhooks "<module>/api/internal/webhooks"`,
		`kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"`,
		"var hooksEnv kitwebhooks.Env",
		"config.Load(&hooksEnv)",
		"hooksEnv.Options(cfg, web.PublicOrigin)",
		"hookBindings := appwebhooks.Bindings()",
		"kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithJobs(jobsClient))...)",
		"app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit(\"webhook\")),",
		"app.WithRoutes(hooks.Routes(authn)),",
		`app.WithCommand("webhooks", hooks.Command()),`,
		"hooksEnv.Options(cfg, hooksWeb.PublicOrigin)",
		"hooks.Work(w)",
		"spinup db migrate",
		"spinup doctor",
		"webhooks-wired",
		"api/internal/webhooks/webhooks.go",
		render.DocsBase + "build/webhooks.md",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The owner reviews the merge. The steps never ask for a paste with no check.
	for _, gone := range []string{"paste", "Paste"} {
		if strings.Contains(steps, gone) {
			t.Errorf("the next steps hold %q", gone)
		}
	}
}
