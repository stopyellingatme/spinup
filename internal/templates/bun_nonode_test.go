package templates_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestBunNoNodeGeneratedFiles(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"embed", "node"} {
		for _, pm := range []string{"bun", "pnpm"} {
			for _, client := range []string{"openapi-fetch", "heyapi"} {
				t.Run(mode+"/"+pm+"/"+client, func(t *testing.T) {
					t.Parallel()
					tree := testutil.RenderPack(t, []string{"base", "api", "web", "ci", "deploy"}, map[string]any{
						"app_name": "todo", "module": "example.com/todo", "modules": "ci,deploy",
						"frontend_mode": mode, "package_manager": pm, "api_client": client,
					})
					bunEmbed := mode == "embed" && pm == "bun"
					for _, path := range []string{
						".github/workflows/ci.yml", ".github/workflows/e2e.yml", ".github/workflows/upgrade-check.yml",
					} {
						data := bunNoNodeRead(t, tree, path)
						if bunEmbed {
							bunNoNodeCheck(t, path, data)
							bunNoNodeContains(t, path, data, "oven-sh/setup-bun@", "bun-version: "+stackversions.MustLoad().NPM["bun"])
						} else {
							bunNoNodeContains(t, path, data, "actions/setup-node@")
							if pm == "bun" {
								bunNoNodeContains(t, path, data, "npm install --global bun@"+stackversions.MustLoad().NPM["bun"])
							} else {
								bunNoNodeContains(t, path, data, "pnpm")
							}
							if strings.Contains(data, "bun --bun") || strings.Contains(data, "bunx --bun") || strings.Contains(data, "oven-sh/setup-bun") {
								t.Errorf("%s changed the legacy toolchain", path)
							}
						}
					}
					if bunEmbed {
						path := "deploy/Dockerfile.api"
						data := bunNoNodeRead(t, tree, path)
						bunNoNodeCheck(t, path, data)
						image, err := stackversions.MustLoad().Image("oven-bun")
						if err != nil {
							t.Fatal(err)
						}
						bunNoNodeContains(t, path, data, "FROM "+image.Ref()+" AS web-build",
							"RUN rm -f /usr/local/bun-node-fallback-bin/node",
							"ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
							"RUN bun install --frozen-lockfile --ignore-scripts",
							"RUN bunx --bun --no-install svelte-kit sync && bun --bun run build")
						if _, err := fs.Stat(tree, "web/bunfig.toml"); !errors.Is(err, fs.ErrNotExist) {
							t.Errorf("web/bunfig.toml must be absent: %v", err)
						}
						ci := bunNoNodeRead(t, tree, ".github/workflows/ci.yml")
						bunNoNodeContains(t, "ci.yml", ci, "bun --bun run gen:client", "bun --bun run check", "bun --bun run test --passWithNoTests")
						if client == "heyapi" {
							bunNoNodeContains(t, "ci.yml", ci, "bunx --bun --no-install openapi-typescript")
						}
						e2e := bunNoNodeRead(t, tree, ".github/workflows/e2e.yml")
						bunNoNodeContains(t, "e2e.yml", e2e, "bunx --bun --no-install playwright install --with-deps chromium",
							"bun --bun run build", "bun --bun run test:e2e")
					}
					bunNoNodePackage(t, tree, bunEmbed, client)
				})
			}
		}
	}
}

func bunNoNodeRead(t *testing.T, tree fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(tree, path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func bunNoNodeContains(t *testing.T, path, data string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(data, want) {
			t.Errorf("%s lacks %q", path, want)
		}
	}
}

func bunNoNodeCheck(t *testing.T, path, data string) {
	t.Helper()
	for _, pattern := range []string{`setup-node`, `npm install`, `corepack`, `pnpm`, `\bnpx\b`} {
		if regexp.MustCompile(pattern).MatchString(data) {
			t.Errorf("%s contains forbidden tool %q", path, pattern)
		}
	}
	command := regexp.MustCompile(`(^|[\s;&|=/])node($|[\s;&|])`)
	for _, line := range strings.Split(data, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") ||
			(path == "deploy/Dockerfile.api" && line == "RUN rm -f /usr/local/bun-node-fallback-bin/node") {
			continue
		}
		if command.MatchString(line) {
			t.Errorf("%s contains a node command: %s", path, line)
		}
	}
}

func bunNoNodePackage(t *testing.T, tree fs.FS, bunEmbed bool, client string) {
	t.Helper()
	var pkg struct {
		Engines map[string]string `json:"engines"`
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(bunNoNodeRead(t, tree, "web/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	engines := map[string]string{"node": ">=24"}
	if bunEmbed {
		engines = map[string]string{"bun": ">=" + stackversions.MustLoad().NPM["bun"]}
	}
	if !reflect.DeepEqual(pkg.Engines, engines) {
		t.Errorf("engines = %v, want %v", pkg.Engines, engines)
	}
	scripts := map[string]string{
		"dev": "vite dev", "build": "vite build", "preview": "vite preview", "prepare": "svelte-kit sync",
		"check": "svelte-kit sync && svelte-check --tsconfig ./tsconfig.json", "test": "vitest run", "test:e2e": "playwright test",
		"gen:client": "openapi-typescript ../api/openapi/bundle.gen.yaml -o src/lib/api/schema.d.ts",
	}
	if client == "heyapi" {
		scripts["gen:client"] = "openapi-ts --input ../api/openapi/bundle.gen.yaml --output src/lib/api/client"
	}
	if bunEmbed {
		binary := regexp.MustCompile(`(^|&& )((vite|svelte-kit|svelte-check|vitest|playwright|openapi-ts|openapi-typescript) )`)
		for name, script := range scripts {
			scripts[name] = binary.ReplaceAllString(script, "${1}bun --bun ${2}")
		}
	}
	if !reflect.DeepEqual(pkg.Scripts, scripts) {
		t.Errorf("scripts = %v, want %v", pkg.Scripts, scripts)
	}
}
