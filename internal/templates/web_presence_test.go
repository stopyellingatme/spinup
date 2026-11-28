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
	answers := map[string]any{"app_name": "todo", "module": "example.com/todo", "modules": "ci,deploy", "frontend_mode": "node", "package_manager": "pnpm"}
	for key, value := range extra {
		answers[key] = value
	}
	return answers
}

func TestAPIOnlyHasNoSPA(t *testing.T) {
	t.Parallel()
	// spinup new --api-only sets frontend_mode=node today. After the default flip, the
	// answer is embed. Neither answer may give an API-only app the SPA wiring.
	for _, mode := range []string{"embed", "node"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			fsys := testutil.RenderPack(t, []string{"base", "api", "deploy"}, presenceAnswers(map[string]any{"frontend_mode": mode}))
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
		})
	}
}

func TestWebdistFromWebPack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		want bool
	}{{"embed", true}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			fsys := testutil.RenderPack(t, []string{"base", "api", "web"}, presenceAnswers(map[string]any{"frontend_mode": tc.mode}))
			for _, name := range webdistFiles {
				_, err := fs.Stat(fsys, name)
				if got := err == nil; got != tc.want {
					t.Errorf("frontend_mode=%s: %s exists = %v, want %v", tc.mode, name, got, tc.want)
				}
			}
			main := readDeployFile(t, fsys, "api/cmd/api/main.go")
			if got := strings.Contains(main, "app.WithSPA(webdist.FS)"); got != tc.want {
				t.Errorf("frontend_mode=%s: main.go has WithSPA = %v, want %v", tc.mode, got, tc.want)
			}
		})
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
