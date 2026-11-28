package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The api, base, and deploy packs read "has web" from the answer api_client (ADR 0041,
// sections 6.1 and 7). Only the web pack declares api_client.

var webdistFiles = []string{
	"api/internal/webdist/embed.go",
	"api/internal/webdist/stub.go",
	"api/internal/webdist/.gitignore",
}

func presenceAnswers(extra map[string]any) map[string]any {
	answers := map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "ci,deploy"}
	for key, value := range extra {
		answers[key] = value
	}
	return answers
}

func TestAPIOnlyHasNoSPA(t *testing.T) {
	t.Parallel()
	// An API-only app has no web pack and no api_client, so it has no SPA wiring.
	fsys := testutil.RenderPack(t, []string{"base", "api", "deploy"}, presenceAnswers(nil))
	err := fs.WalkDir(fsys, ".", func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "api/internal/webdist") {
			t.Errorf("API-only app renders %s", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	main := readDeployFile(t, fsys, "api/cmd/api/main.go")
	if strings.Contains(main, "webdist") || strings.Contains(main, "WithSPA") {
		t.Errorf("API-only main.go has SPA wiring:\n%s", main)
	}
	dockerfile := readDeployFile(t, fsys, "deploy/Dockerfile.api")
	for _, bad := range []string{"-tags embedweb", "web-build", "--build-context web", "internal/webdist"} {
		if strings.Contains(dockerfile, bad) {
			t.Errorf("API-only Dockerfile.api contains %q:\n%s", bad, dockerfile)
		}
	}
}

func TestWebdistFromWebPack(t *testing.T) {
	t.Parallel()
	fsys := testutil.RenderPack(t, []string{"base", "api", "web"}, presenceAnswers(nil))
	for _, name := range webdistFiles {
		if _, err := fs.Stat(fsys, name); err != nil {
			t.Errorf("web app does not render %s: %v", name, err)
		}
	}
	main := readDeployFile(t, fsys, "api/cmd/api/main.go")
	if !strings.Contains(main, "app.WithSPA(webdist.FS)") {
		t.Errorf("web app main.go has no app.WithSPA(webdist.FS):\n%s", main)
	}
}

func TestWebPresenceIgnoresShadcn(t *testing.T) {
	t.Parallel()
	files := []string{"deploy/environments/staging.toml", "deploy/environments/production.toml", "deploy/Caddyfile"}
	read := func(packs []string, extra map[string]any) map[string]string {
		fsys := testutil.RenderPack(t, packs, presenceAnswers(extra))
		out := map[string]string{}
		for _, name := range files {
			out[name] = readDeployFile(t, fsys, name)
		}
		return out
	}
	withWeb := []string{"base", "api", "web", "deploy"}
	base := read(withWeb, nil)
	// The shadcn_registry answer does not change the deploy files. api_client is the signal.
	for _, registry := range []string{"1.7.0", "9.9.9"} {
		got := read(withWeb, map[string]any{"shadcn_registry": registry})
		for _, name := range files {
			if got[name] != base[name] {
				t.Errorf("shadcn_registry=%q changes %s:\n%s", registry, name, got[name])
			}
		}
	}
	apiOnly := read([]string{"base", "api", "deploy"}, nil)
	// The Caddyfile is the same with and without the web pack: the API serves the web app.
	for _, name := range files[:2] {
		if apiOnly[name] == base[name] {
			t.Errorf("%s is the same with and without the web pack", name)
		}
	}
	for _, name := range files[:2] {
		if !strings.Contains(base[name], `smoke_urls = ["/"]`) || !strings.Contains(apiOnly[name], "smoke_urls = []") {
			t.Errorf("%s: smoke_urls do not follow api_client", name)
		}
	}
}
