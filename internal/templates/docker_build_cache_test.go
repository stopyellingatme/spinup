package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestDockerBuildCache(t *testing.T) {
	t.Parallel()
	tree := testutil.RenderPack(t, []string{"base", "api", "web", "deploy", "jobs"}, map[string]any{
		"app_name": "todo", "module": "example.com/todo", "modules": "jobs",
	})
	api := readDeployFile(t, tree, "deploy/Dockerfile.api")
	const compilerMount = "--mount=type=cache,target=/root/.cache/go-build"
	for binary, tags := range map[string]string{"api": " -tags embedweb", "worker": ""} {
		want := "RUN " + compilerMount + " \\\n" +
			"    CGO_ENABLED=0 go build" + tags + " -trimpath -ldflags \"-s -w -X main.version=${VERSION}\" -o /out/" + binary + " ./cmd/" + binary
		if !strings.Contains(api, want+"\n") {
			t.Errorf("%s build must use the Go build cache", binary)
		}
	}
	// The web stage is the bun stage. It has no Node image, no pnpm, and no corepack.
	if !strings.Contains(api, " AS web-build\n") || !strings.Contains(api, "RUN bun install --frozen-lockfile --ignore-scripts\n") {
		t.Error("deploy/Dockerfile.api has no bun web stage")
	}
	for _, banned := range []string{"FROM node", "pnpm", "corepack", "npm install"} {
		if strings.Contains(api, banned) {
			t.Errorf("deploy/Dockerfile.api holds %q", banned)
		}
	}

	ignore := readDeployFile(t, tree, "api/.dockerignore")
	for _, rule := range []string{"bin/", "tmp/", "internal/webdist/dist/"} {
		if !strings.Contains(ignore, "\n"+rule+"\n") {
			t.Errorf("API build context includes %s", rule)
		}
	}
	for _, name := range []string{"api/go.mod", "api/go.sum", "api/cmd/api/main.go"} {
		if _, err := fs.Stat(tree, name); err != nil {
			t.Error(err)
		}
	}
}

// TestDockerBuildCacheAPIOnly checks that an app with no web pack builds no web stage and
// does not embed a web app.
func TestDockerBuildCacheAPIOnly(t *testing.T) {
	t.Parallel()
	tree := testutil.RenderPack(t, []string{"base", "api", "deploy"}, map[string]any{
		"app_name": "todo", "module": "example.com/todo", "modules": "",
	})
	api := readDeployFile(t, tree, "deploy/Dockerfile.api")
	for _, banned := range []string{"web-build", "embedweb", "webdist", "bun"} {
		if strings.Contains(api, banned) {
			t.Errorf("deploy/Dockerfile.api of an API-only app holds %q", banned)
		}
	}
	main := readDeployFile(t, tree, "api/cmd/api/main.go")
	for _, banned := range []string{"webdist", "WithSPA"} {
		if strings.Contains(main, banned) {
			t.Errorf("api/cmd/api/main.go of an API-only app holds %q", banned)
		}
	}
	if _, err := fs.Stat(tree, "api/internal/webdist/embed.go"); err == nil {
		t.Error("an API-only app has api/internal/webdist/embed.go")
	}
}
