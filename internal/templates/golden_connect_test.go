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
	_ "github.com/stopyellingatme/spinup/internal/doctor/connectwired"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// connectPacks and connectModules are the render of the golden row connect (ADR 0049 section 11).
var connectPacks = []string{"base", "api", "web", "auth", "connect"}

const connectModules = "auth,connect"

// connectGoldenFiles are the files of the golden row connect.
var connectGoldenFiles = []string{
	"AGENTS.md",
	"api/cmd/api/main.go",
	"api/db/kit/00020_connect.sql",
	"api/internal/connect/connect.go",
	"web/src/lib/connect.ts",
	"web/src/lib/connect.test.ts",
	"web/src/lib/connect-role.ts",
	"web/src/routes/settings/connections/+page.ts",
	"web/src/routes/settings/connections/+page.svelte",
	"web/src/routes/+layout.svelte",
}

// connectAPILines are the lines of ADR 0049 section 11.2 in api/cmd/api/main.go.
var connectAPILines = []string{
	`appconnect "example.com/todo/api/internal/connect"`,
	`kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"`,
	`"github.com/stopyellingatme/spinup/kit/crypt"`,
	"var cryptEnv crypt.Env",
	"config.Load(&cryptEnv)",
	"keys, err := crypt.Load(cfg, cryptEnv)",
	"if errors.Is(err, crypt.ErrNoKeys) {",
	"slog.Warn(",
	"connectProviders, err := appconnect.Providers(cfg)",
	"connectSvc, err := kitconnect.New(pool, keys, connectProviders,",
	"kitconnect.WithPublicOrigin(web.PublicOrigin),",
	"kitconnect.WithRoles(roles.Set),",
	"kitconnect.WithLogger(slog.Default()),",
	"app.WithRoutes(connectSvc.Routes(authn)),",
	`app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),`,
}

// connectAbsent are the texts that no file holds without the module.
var connectAbsent = []string{"kitconnect", "appconnect", "connectSvc", "crypt.", "cryptEnv", "/settings/connections", "connect-role"}

func connectRead(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestConnectPack checks the pack of ADR 0049 section 11.1: its requirement, the classes of its
// files, its fragment, and the kit migration number 00020.
func TestConnectPack(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "connect")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pack.Requires, []string{"auth"}) {
		t.Errorf("requires = %v, want [auth]", pack.Requires)
	}
	if pack.Description == "" {
		t.Error("the pack has no description")
	}
	classes := map[string]string{}
	for _, file := range pack.Files {
		classes[file.Path] = file.Class
	}
	for path, want := range map[string]string{
		"api/db/kit/00020_connect.sql":                     "seed",
		"api/internal/connect/connect.go":                  "scaffold",
		"web/src/lib/connect.ts":                           "managed",
		"web/src/lib/connect.test.ts":                      "managed",
		"web/src/lib/connect-role.ts":                      "scaffold",
		"web/src/routes/settings/connections/+page.ts":     "scaffold",
		"web/src/routes/settings/connections/+page.svelte": "scaffold",
	} {
		if got := classes[path]; got != want {
			t.Errorf("%s has the class %q, want %q", path, got, want)
		}
	}
	if len(classes) != 7 {
		t.Errorf("the pack has %d files, want 7: %v", len(classes), classes)
	}
	if _, err := fs.Stat(pack.FS, "fragments/agents-rows.md.tmpl"); err != nil {
		t.Errorf("the pack has no agents rows fragment: %v", err)
	}
	if !slices.Contains(agentRowPacks, "connect") {
		t.Error("agentRowPacks does not hold connect")
	}
	if _, err := os.Stat(filepath.Join("packs", "connect", "files", "api", "db", "kit", "00020_connect.sql")); err != nil {
		t.Errorf("the pack has no kit migration 00020: %v", err)
	}
}

// TestConnectWiring checks the branch of ADR 0049 section 11.2 in api/cmd/api/main.go, the admin
// link of section 11.4, the scaffold file of section 11.2, and the page of section 11.3.
func TestConnectWiring(t *testing.T) {
	t.Parallel()
	all := testutil.RenderPack(t, connectPacks, webAppAnswers(connectModules))
	api := connectRead(t, all, "api/cmd/api/main.go")
	for _, want := range connectAPILines {
		if strings.Count(api, want) != 1 {
			t.Errorf("api/cmd/api/main.go holds %q %d times, want 1", want, strings.Count(api, want))
		}
	}
	// Without the audit module the service writes no audit event (ADR 0049 section 10.3).
	if strings.Contains(api, "kitconnect.WithAudit()") {
		t.Error("api/cmd/api/main.go passes WithAudit without the audit module")
	}
	// The warning has a Try: line, and only crypt.ErrNoKeys goes on (ADR 0048 section 6.2).
	if !strings.Contains(api, "DATA_KEYS") || !strings.Contains(api, "Try:") || !strings.Contains(api, "} else if err != nil {") {
		t.Error("api/cmd/api/main.go does not warn for crypt.ErrNoKeys with a Try: line and stop for each other error")
	}
	scaffold := connectRead(t, all, "api/internal/connect/connect.go")
	for _, want := range []string{
		"package connect",
		`kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"`,
		"func Providers(cfg config.Base) ([]kitconnect.Provider, error) {",
		"return []kitconnect.Provider{}, nil",
		"kitconnect.GenericOptions{",
		`Name:          "calendar",`,
		"kitconnect.LoadEnv(\"calendar\")",
		"kitconnect.ErrNotConfigured",
		"example.com",
	} {
		if !strings.Contains(scaffold, want) {
			t.Errorf("api/internal/connect/connect.go has no %q", want)
		}
	}
	layout := connectRead(t, all, "web/src/routes/+layout.svelte")
	const link = "if (canManageConnections(data.user)) links.push({ href: '/settings/connections', label: 'Connections' });"
	if strings.Count(layout, link) != 1 {
		t.Errorf("+layout.svelte does not hold the admin link %q one time", link)
	}
	if !strings.Contains(layout, "import { canManageConnections } from '#lib/connect-role.js';") || !strings.Contains(layout, "links={menuLinks}") {
		t.Error("+layout.svelte does not import the admin rule or pass the menu links")
	}
	load := connectRead(t, all, "web/src/routes/settings/connections/+page.ts")
	if !strings.Contains(load, "requireRole(user, url, connectAdminRole);") || !strings.Contains(load, "import { requireRole } from '#lib/auth.js';") {
		t.Error("the load does not call requireRole with the admin role")
	}
	page := connectRead(t, all, "web/src/routes/settings/connections/+page.svelte")
	for _, want := range []string{"startConnection", "location.href", "AlertDialog", "removeConnection", "readReturn", "replace: true", "account_label"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	for _, unwanted := range []string{"token", "scopes", "account_id"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the page shows %q", unwanted)
		}
	}
}

// TestConnectWiringModules checks the options that depend on the audit and apikeys modules.
func TestConnectWiringModules(t *testing.T) {
	t.Parallel()
	all := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "apikeys", "audit", "connect"}, webAppAnswers("auth,apikeys,audit,connect"))
	api := connectRead(t, all, "api/cmd/api/main.go")
	for _, want := range []string{"kitconnect.WithAudit(),", `apikeys.WithSessionOnly("/api/admin/tenants", "/api/admin/entry/", kitconnect.SessionPrefix)`} {
		if strings.Count(api, want) != 1 {
			t.Errorf("api/cmd/api/main.go with apikeys and audit holds %q %d times, want 1", want, strings.Count(api, want))
		}
	}
	billing := connectRead(t, testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs", "apikeys", "billing", "connect"}, webAppAnswers("auth,jobs,apikeys,billing,connect")), "api/cmd/api/main.go")
	if !strings.Contains(billing, `apikeys.WithSessionOnly("/api/admin/tenants", "/api/admin/entry/", kitbilling.SessionPrefix, kitconnect.SessionPrefix)`) {
		t.Error("api/cmd/api/main.go with billing and connect does not pass both prefixes to apikeys.WithSessionOnly")
	}
	if strings.Count(billing, `"log/slog"`) != 1 {
		t.Error("api/cmd/api/main.go with billing and connect does not import log/slog one time")
	}
}

// TestConnectAbsent checks that an app without the module gets no line of the module, and that
// main.go and the layout keep the bytes of the golden trees (ADR 0049 section 11.6). The worker
// main.go has the same bytes with and without the module.
func TestConnectAbsent(t *testing.T) {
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
	for _, name := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go", "web/src/routes/+layout.svelte"} {
		got := connectRead(t, billing, name)
		if name == "api/cmd/worker/main.go" && got != golden("billing", name) {
			t.Errorf("%s differs from the golden tree billing", name)
		}
		for _, unwanted := range connectAbsent {
			if strings.Contains(got, unwanted) {
				t.Errorf("%s holds %q without the connect module", name, unwanted)
			}
		}
	}
	if _, err := fs.Stat(billing, "api/internal/connect/connect.go"); err == nil {
		t.Error("a render without the module has api/internal/connect/connect.go")
	}
	answers := func(modules string) map[string]any {
		return map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": modules}
	}
	without := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs"}, answers("auth,jobs"))
	with := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "jobs", "connect"}, answers("auth,jobs,connect"))
	if connectRead(t, with, "api/cmd/worker/main.go") != connectRead(t, without, "api/cmd/worker/main.go") {
		t.Error("the worker main.go changes with the connect module")
	}
}

// TestConnectRenderDoctor runs the check connect-wired on the rendered wiring. A new app has no
// provider, so the check warns (ADR 0049 section 14.3).
func TestConnectRenderDoctor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	all := testutil.RenderPack(t, connectPacks, webAppAnswers(connectModules))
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
	lock.Packs = connectPacks
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	for _, check := range doctor.Checks(doctor.Local, true) {
		if check.ID == "connect-wired" {
			got := check.Run(t.Context(), &doctor.Context{Root: root})
			if got.Status != doctor.Warn || !strings.Contains(got.Message, "Providers") {
				t.Fatalf("rendered wiring=%+v", got)
			}
			return
		}
	}
	t.Fatal("connect-wired is not registered")
}

func TestGoldenConnect(t *testing.T) {
	t.Parallel()
	const name = "connect"
	if !testutil.GoldenSelected(t, name) {
		return
	}
	if _, err := os.Stat(filepath.Join(testutil.RepoRoot(t), "testdata/golden", name)); os.IsNotExist(err) && os.Getenv("SPINUP_GOLDEN_UPDATE") != "1" {
		t.Skipf("golden tree %s is created by the main loop", name)
	}
	render := func() (fs.FS, error) {
		all := testutil.RenderPack(t, connectPacks, webAppAnswers(connectModules))
		checkEmbedRender(t, all)
		selected := fstest.MapFS{}
		for _, file := range connectGoldenFiles {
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
