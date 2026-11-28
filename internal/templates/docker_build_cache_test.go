package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestDockerBuildCache(t *testing.T) {
	t.Parallel()
	for _, pm := range []string{"pnpm", "bun"} {
		t.Run(pm, func(t *testing.T) {
			tree := testutil.RenderPack(t, []string{"base", "api", "web", "deploy", "jobs"}, map[string]any{
				"app_name": "todo", "module": "example.com/todo", "modules": "jobs", "frontend_mode": "node", "package_manager": pm,
			})
			api := readDeployFile(t, tree, "deploy/Dockerfile.api")
			const compilerMount = "--mount=type=cache,target=/root/.cache/go-build"
			for _, binary := range []string{"api", "worker"} {
				want := "RUN " + compilerMount + " \\\n" +
					"    CGO_ENABLED=0 go build -trimpath -ldflags \"-s -w -X main.version=${VERSION}\" -o /out/" + binary + " ./cmd/" + binary
				if !strings.Contains(api, want+"\n") {
					t.Errorf("%s build must use the Go build cache", binary)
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
		})
	}
}
