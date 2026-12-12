package templates_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/doctor"
	_ "github.com/stopyellingatme/spinup/internal/doctor/webhookswired"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// webhooksPacks and webhooksModules are the render of the golden row webhooks (ADR 0044 section 11).
var webhooksPacks = []string{"base", "api", "web", "auth", "jobs", "webhooks"}

const webhooksModules = "auth,jobs,webhooks"

// webhooksGoldenFiles are the files of the golden row webhooks.
var webhooksGoldenFiles = []string{
	"AGENTS.md",
	"api/cmd/api/main.go",
	"api/cmd/worker/main.go",
	"api/db/kit/00019_webhook_events.sql",
	"api/internal/webhooks/webhooks.go",
	"web/src/lib/webhooks-admin.ts",
	"web/src/lib/webhooks-admin.test.ts",
	"web/src/routes/admin/webhooks/+page.ts",
	"web/src/routes/admin/webhooks/+page.svelte",
	"web/src/routes/+layout.svelte",
}

// webhooksAPILines are the lines of ADR 0044 section 11.2 in api/cmd/api/main.go.
var webhooksAPILines = []string{
	`appwebhooks "example.com/todo/api/internal/webhooks"`,
	`kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"`,
	"var hooksEnv kitwebhooks.Env",
	"config.Load(&hooksEnv)",
	"hooksEnv.Options(cfg, web.PublicOrigin)",
	"hookBindings := appwebhooks.Bindings()",
	"kitwebhooks.New(pool, hookBindings,",
	"kitwebhooks.WithJobs(jobsClient)",
	"app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit(\"webhook\")),",
	"app.WithRoutes(hooks.Routes(authn)),",
	`app.WithCommand("webhooks", hooks.Command()),`,
}

// webhooksWorkerLines are the lines of ADR 0044 section 11.2 in api/cmd/worker/main.go.
var webhooksWorkerLines = []string{
	`appwebhooks "example.com/todo/api/internal/webhooks"`,
	`kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"`,
	"var hooksEnv kitwebhooks.Env",
	"hooksEnv.Options(cfg, hooksWeb.PublicOrigin)",
	"hookBindings := appwebhooks.Bindings()",
	"kitwebhooks.New(pool, hookBindings,",
	"hooks.Work(w)",
}

func webhooksRender(t *testing.T, packs []string, modules string) fs.FS {
	t.Helper()
	answers := webAppAnswers(modules)
	answers["monitoring_profile"] = "none"
	return testutil.RenderPack(t, packs, answers)
}

func webhooksRead(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestWebhooksPack checks the pack of ADR 0044 section 11.1: its requirements, the classes of its
// files, and its fragment.
func TestWebhooksPack(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "webhooks")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pack.Requires, []string{"auth", "jobs"}) {
		t.Errorf("requires = %v, want [auth jobs]", pack.Requires)
	}
	if pack.Description == "" {
		t.Error("the pack has no description")
	}
	classes := map[string]string{}
	for _, file := range pack.Files {
		classes[file.Path] = file.Class
	}
	for path, want := range map[string]string{
		"api/db/kit/00019_webhook_events.sql":        "seed",
		"api/internal/webhooks/webhooks.go":          "scaffold",
		"web/src/lib/webhooks-admin.ts":              "managed",
		"web/src/lib/webhooks-admin.test.ts":         "managed",
		"web/src/routes/admin/webhooks/+page.ts":     "scaffold",
		"web/src/routes/admin/webhooks/+page.svelte": "scaffold",
	} {
		if got := classes[path]; got != want {
			t.Errorf("%s has the class %q, want %q", path, got, want)
		}
	}
	if len(classes) != 6 {
		t.Errorf("the pack has %d files, want 6: %v", len(classes), classes)
	}
	if _, err := fs.Stat(pack.FS, "fragments/agents-rows.md.tmpl"); err != nil {
		t.Errorf("the pack has no agents rows fragment: %v", err)
	}
	if !slices.Contains(agentRowPacks, "webhooks") {
		t.Error("agentRowPacks does not hold webhooks")
	}
}

// TestWebhooksWiring checks the branches of ADR 0044 section 11.2 in the two main.go files, the
// admin link of section 9.3, and the scaffold file of section 4.7.
func TestWebhooksWiring(t *testing.T) {
	t.Parallel()
	all := webhooksRender(t, webhooksPacks, webhooksModules)
	api := webhooksRead(t, all, "api/cmd/api/main.go")
	for _, want := range webhooksAPILines {
		if strings.Count(api, want) != 1 {
			t.Errorf("api/cmd/api/main.go holds %q %d times, want 1", want, strings.Count(api, want))
		}
	}
	// Without billing, the webhooks branch makes the jobs client itself.
	if strings.Count(api, "jobsClient, err := jobs.New(pool)") != 1 {
		t.Error("api/cmd/api/main.go does not make one jobs client")
	}
	worker := webhooksRead(t, all, "api/cmd/worker/main.go")
	for _, want := range webhooksWorkerLines {
		if strings.Count(worker, want) != 1 {
			t.Errorf("api/cmd/worker/main.go holds %q %d times, want 1", want, strings.Count(worker, want))
		}
	}
	scaffold := webhooksRead(t, all, "api/internal/webhooks/webhooks.go")
	for _, want := range []string{
		"package webhooks",
		`kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"`,
		"func Bindings() []kitwebhooks.Binding {",
		"return []kitwebhooks.Binding{}",
		"Resolver:",
		"Handlers:",
		"-- spinup:tenant-scope resolver:",
	} {
		if !strings.Contains(scaffold, want) {
			t.Errorf("api/internal/webhooks/webhooks.go has no %q", want)
		}
	}
	layout := webhooksRead(t, all, "web/src/routes/+layout.svelte")
	const link = "if (data.user?.operator) links.push({ href: '/admin/webhooks', label: 'Webhooks' });"
	if strings.Count(layout, link) != 1 {
		t.Errorf("+layout.svelte does not hold the operator link %q one time", link)
	}
	if !strings.Contains(layout, "links={menuLinks}") {
		t.Error("+layout.svelte does not pass the menu links to the user menu")
	}
	load := webhooksRead(t, all, "web/src/routes/admin/webhooks/+page.ts")
	if !strings.Contains(load, "requireOperator(user, url);") || !strings.Contains(load, "import { requireOperator } from '#lib/auth.js';") {
		t.Error("the admin load does not call requireOperator(user, url)")
	}
	page := webhooksRead(t, all, "web/src/routes/admin/webhooks/+page.svelte")
	for _, want := range []string{"last_error_code", "last_error", "has_payload", "AlertDialog", "The payload is gone"} {
		if !strings.Contains(page, want) {
			t.Errorf("the admin page has no %q", want)
		}
	}
	if strings.Contains(page, "payload:") || strings.Contains(page, ".payload") {
		t.Error("the admin page shows a payload")
	}

	// With billing, the webhooks branch uses the jobs client of the billing branch.
	billing := webhooksRead(t, webhooksRender(t, []string{"base", "api", "web", "auth", "jobs", "billing", "webhooks"}, "auth,jobs,billing,webhooks"), "api/cmd/api/main.go")
	if strings.Count(billing, "jobsClient, err := jobs.New(pool)") != 1 || !strings.Contains(billing, "kitwebhooks.WithJobs(jobsClient)") {
		t.Error("api/cmd/api/main.go with billing and webhooks does not share one jobs client")
	}
}

// TestWebhooksAbsent checks that an app without the module gets no line of the module, and that
// the two main.go files and the layout keep the bytes of the golden trees (ADR 0044 section 11.7).
func TestWebhooksAbsent(t *testing.T) {
	t.Parallel()
	root := testutil.RepoRoot(t)
	golden := func(tree, name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "testdata/golden", tree, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	billing := testutil.RenderPack(t, []string{"base", "api", "web", "deploy", "auth", "jobs", "billing"},
		map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "auth,jobs,billing"})
	jobs := testutil.RenderPack(t, []string{"base", "api", "deploy", "jobs"},
		map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "ci,jobs"})
	for _, tc := range []struct {
		tree string
		fsys fs.FS
		name string
	}{
		{"billing", billing, "api/cmd/api/main.go"},
		{"billing", billing, "api/cmd/worker/main.go"},
		{"billing", billing, "web/src/routes/+layout.svelte"},
		{"jobs", jobs, "api/cmd/api/main.go"},
		{"jobs", jobs, "api/cmd/worker/main.go"},
	} {
		got := webhooksRead(t, tc.fsys, tc.name)
		if tc.tree != "jobs" && tc.name == "api/cmd/worker/main.go" && !strings.Contains(got, "tenantAdmin.Work(w)") {
			t.Error("the worker lacks lifecycle jobs")
		}
		if tc.tree == "jobs" {
			if got != golden(tc.tree, tc.name) {
				t.Errorf("%s differs from the golden tree %s", tc.name, tc.tree)
			}
		}
		for _, unwanted := range []string{"kitwebhooks", "appwebhooks", "hooksEnv", "/admin/webhooks"} {
			if strings.Contains(got, unwanted) {
				t.Errorf("%s holds %q without the webhooks module", tc.name, unwanted)
			}
		}
	}
	if _, err := fs.Stat(billing, "api/internal/webhooks/webhooks.go"); err == nil {
		t.Error("a render without the module has api/internal/webhooks/webhooks.go")
	}
}

// TestWebhooksRenderDoctor runs the check webhooks-wired on the rendered wiring. A new app has no
// binding, so the check warns (ADR 0044 section 13.3).
func TestWebhooksRenderDoctor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	all := webhooksRender(t, webhooksPacks, webhooksModules)
	if err := fs.WalkDir(all, "api", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(all, path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	lock := manifest.New()
	lock.Packs = webhooksPacks
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "webhooks-wired" {
			got := check.Run(t.Context(), &doctor.Context{Root: root})
			if got.Status != doctor.Warn || !strings.Contains(got.Message, "Bindings") {
				t.Fatalf("rendered wiring=%+v", got)
			}
			return
		}
	}
	t.Fatal("webhooks-wired is not registered")
}

func TestGoldenWebhooks(t *testing.T) {
	t.Parallel()
	const name = "webhooks"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	render := func() (fs.FS, error) {
		all := webhooksRender(t, webhooksPacks, webhooksModules)
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range webhooksGoldenFiles {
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
