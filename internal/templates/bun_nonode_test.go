package templates_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestBunNoNodeGeneratedFiles(t *testing.T) {
	t.Parallel()
	for _, client := range []string{"openapi-fetch", "heyapi"} {
		t.Run(client, func(t *testing.T) {
			t.Parallel()
			tree := testutil.RenderPack(t, []string{"base", "api", "web", "ci", "deploy"}, map[string]any{
				"app_name": "todo", "module": "example.com/todo", "modules": "ci,deploy", "api_client": client,
			})
			for _, path := range []string{
				".github/workflows/ci.yml", ".github/workflows/e2e.yml", ".github/workflows/upgrade-check.yml",
			} {
				data := bunNoNodeRead(t, tree, path)
				bunNoNodeCheck(t, path, data)
				bunNoNodeContains(t, path, data, "oven-sh/setup-bun@", "bun-version: "+stackversions.MustLoad().NPM["bun"])
			}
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
			bunNoNodePackage(t, tree, client)
		})
	}
}

// bunNoNodeWebWords are the terms of the removed node arm (ADR 0041, sections 1.4 and 5.2).
var bunNoNodeWebWords = []string{"hooks.server", "+page.server", "adapter-node", "Dockerfile.web", "pnpm"}

// bunNoNodeWebAllowed lists the hits that stay until a later step, by output path and term.
// The shared files web/package.json and web/bun.lock lose adapter-node in ML2 (ADR 0041,
// section 5.3). The other two hits are lines of the default tree, which M3.5 must keep byte
// for byte: the build hash list of vite.config.js and the first comment of .dockerignore.
var bunNoNodeWebAllowed = map[string][]string{
	"web/package.json":   {"adapter-node"},
	"web/bun.lock":       {"adapter-node"},
	"web/vite.config.js": {"pnpm"},
	"web/.dockerignore":  {"Dockerfile.web"},
}

// TestBunNoNodeWebPack checks that no file of the web pack names the removed node arm, for
// each API client, with and without the modules that add web pack files.
func TestBunNoNodeWebPack(t *testing.T) {
	t.Parallel()
	for _, client := range []string{"openapi-fetch", "heyapi"} {
		for _, modules := range []string{"ci,deploy", "ci,deploy,auth,flags"} {
			t.Run(client+"/"+modules, func(t *testing.T) {
				t.Parallel()
				names := []string{"base", "api", "web", "ci", "deploy"}
				if strings.Contains(modules, "auth") {
					names = append(names, "auth", "flags")
				}
				packs := make([]*templates.Pack, 0, len(names))
				for _, name := range names {
					pack, err := templates.Load(templates.Embedded(), name)
					if err != nil {
						t.Fatal(err)
					}
					packs = append(packs, pack)
				}
				answers, err := render.ValidateAnswers(packs, map[string]any{
					"app_name": "todo", "module": "example.com/todo", "modules": modules, "api_client": client,
				})
				if err != nil {
					t.Fatal(err)
				}
				plan, err := render.Render(render.Input{Packs: packs, Answers: answers, Stack: stackversions.MustLoad(), TemplateVersion: "0.0.0-test"})
				if err != nil {
					t.Fatal(err)
				}
				webFiles := 0
				for _, file := range plan.Files {
					if !strings.HasPrefix(file.Template, "web/") {
						continue
					}
					webFiles++
					for _, word := range bunNoNodeWebWords {
						if strings.Contains(string(file.Data), word) && !slices.Contains(bunNoNodeWebAllowed[file.Path], word) {
							t.Errorf("%s (from %s) holds the removed term %q", file.Path, file.Template, word)
						}
					}
				}
				if webFiles == 0 {
					t.Fatal("the render has no file of the web pack")
				}
				for _, removed := range []string{
					"web/src/hooks.server.ts", "web/src/instrumentation.server.ts", "web/src/lib/server/log.ts",
					"web/src/routes/+layout.server.ts", "web/src/routes/+page.server.ts", "web/src/routes/healthz/+server.ts",
					"web/pnpm-lock.yaml", "web/pnpm-workspace.yaml", "deploy/Dockerfile.web",
				} {
					if _, ok := plan.Get(removed); ok {
						t.Errorf("the render holds the removed file %s", removed)
					}
				}
			})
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

func bunNoNodePackage(t *testing.T, tree fs.FS, client string) {
	t.Helper()
	var pkg struct {
		Engines map[string]string `json:"engines"`
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(bunNoNodeRead(t, tree, "web/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	engines := map[string]string{"bun": ">=" + stackversions.MustLoad().NPM["bun"]}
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
	binary := regexp.MustCompile(`(^|&& )((vite|svelte-kit|svelte-check|vitest|playwright|openapi-ts|openapi-typescript) )`)
	for name, script := range scripts {
		scripts[name] = binary.ReplaceAllString(script, "${1}bun --bun ${2}")
	}
	if !reflect.DeepEqual(pkg.Scripts, scripts) {
		t.Errorf("scripts = %v, want %v", pkg.Scripts, scripts)
	}
}
