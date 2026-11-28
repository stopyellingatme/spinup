package service_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

func templateFile(t *testing.T, lang, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testutil.RepoRoot(t), "internal/gen/service/templates", lang, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTemplatePins(t *testing.T) {
	t.Parallel()
	stack, err := stackversions.Load()
	if err != nil {
		t.Fatal(err)
	}
	var cargo struct {
		Dependencies    map[string]any `toml:"dependencies"`
		DevDependencies map[string]any `toml:"dev-dependencies"`
	}
	if err := toml.Unmarshal(templateFile(t, "rust", "Cargo.toml"), &cargo); err != nil {
		t.Fatal(err)
	}
	if len(cargo.Dependencies)+len(cargo.DevDependencies) != len(stack.Crates) {
		t.Fatal("Cargo dependency set differs from stack pins")
	}
	for name, version := range stack.Crates {
		dep := cargo.Dependencies[name]
		if dep == nil {
			dep = cargo.DevDependencies[name]
		}
		if fields, ok := dep.(map[string]any); ok {
			dep = fields["version"]
		}
		if dep != "="+version {
			t.Errorf("crate %s = %v, want =%s", name, dep, version)
		}
	}
	for _, name := range []string{"opentelemetry", "opentelemetry_sdk", "opentelemetry-otlp", "opentelemetry-http", "tracing-opentelemetry"} {
		if stack.Crates[name] == "" {
			t.Errorf("crate %s is missing", name)
		}
	}
	for _, name := range []string{"opentelemetry", "opentelemetry_sdk", "opentelemetry-otlp", "opentelemetry-http"} {
		if stack.Crates[name] != stack.Crates["opentelemetry"] {
			t.Errorf("crate %s = %s, want %s", name, stack.Crates[name], stack.Crates["opentelemetry"])
		}
	}
	var python struct {
		Project struct {
			Dependencies []string `toml:"dependencies"`
		} `toml:"project"`
		Groups struct {
			Dev []string `toml:"dev"`
		} `toml:"dependency-groups"`
	}
	if err := toml.Unmarshal(templateFile(t, "python", "pyproject.toml"), &python); err != nil {
		t.Fatal(err)
	}
	deps := slices.Concat(python.Project.Dependencies, python.Groups.Dev)
	if len(deps) != len(stack.PythonPackages) {
		t.Fatal("Python dependency set differs from stack pins")
	}
	for name, version := range stack.PythonPackages {
		if !slices.Contains(deps, name+"=="+version) {
			t.Errorf("Python dependency %s==%s is missing", name, version)
		}
	}
	for _, name := range []string{"opentelemetry-api", "opentelemetry-sdk", "opentelemetry-exporter-otlp-proto-http", "opentelemetry-instrumentation-fastapi"} {
		if stack.PythonPackages[name] == "" {
			t.Errorf("Python package %s is missing", name)
		}
	}
	for _, name := range []string{"opentelemetry-api", "opentelemetry-sdk", "opentelemetry-exporter-otlp-proto-http"} {
		if stack.PythonPackages[name] != stack.PythonPackages["opentelemetry-api"] {
			t.Errorf("Python package %s = %s, want %s", name, stack.PythonPackages[name], stack.PythonPackages["opentelemetry-api"])
		}
	}
	var bun struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
		PackageManager  string            `json:"packageManager"`
		Scripts         map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(templateFile(t, "bun", "package.json"), &bun); err != nil {
		t.Fatal(err)
	}
	if len(stack.BunPackages) == 0 {
		t.Fatal("bun_packages is empty")
	}
	if got, want := len(bun.Dependencies)+len(bun.DevDependencies), len(stack.BunPackages)+1; got != want {
		t.Fatalf("bun dependency count = %d, want %d", got, want)
	}
	for name, version := range stack.BunPackages {
		dependency, hasDependency := bun.Dependencies[name]
		devDependency, hasDevDependency := bun.DevDependencies[name]
		if hasDependency == hasDevDependency {
			t.Errorf("bun package %s must occur in exactly one dependency set", name)
			continue
		}
		if got := dependency + devDependency; got != version {
			t.Errorf("bun package %s = %q, want %q", name, got, version)
		}
	}
	if bun.DevDependencies["typescript"] != stack.NPM["typescript"] {
		t.Errorf("typescript = %q, want %q", bun.DevDependencies["typescript"], stack.NPM["typescript"])
	}
	if bun.PackageManager != "bun@"+stack.NPM["bun"] {
		t.Errorf("packageManager = %q, want bun@%s", bun.PackageManager, stack.NPM["bun"])
	}
	if got, want := bun.Scripts["typecheck"], "bun --bun tsc --noEmit"; got != want {
		t.Errorf("script typecheck = %q, want %q", got, want)
	}
}

func TestTemplateLockfilesAndAPI(t *testing.T) {
	t.Parallel()
	var apis [][]byte
	for _, tc := range []struct {
		lang      string
		lockfiles []string
	}{
		{"rust", []string{"Cargo.toml", "Cargo.lock"}},
		{"python", []string{"pyproject.toml", "uv.lock"}},
		{"bun", []string{"package.json", "bun.lock"}},
	} {
		in := input(t, config, "differentname", "--lang", tc.lang)
		out, err := generator(t).Run(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		files := out.Plan.FS()
		for _, name := range tc.lockfiles {
			got, err := fs.ReadFile(files, services.ContextDir("differentname")+"/"+name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, templateFile(t, tc.lang, name)) {
				t.Errorf("%s changed", name)
			}
		}
		api, err := fs.ReadFile(files, services.ContextDir("differentname")+"/openapi.yaml")
		if err != nil {
			t.Fatal(err)
		}
		apis = append(apis, api)
	}
	for i := 1; i < len(apis); i++ {
		if !bytes.Equal(apis[0], apis[i]) {
			t.Fatal("the service APIs differ")
		}
	}
}

func TestRenderedOptions(t *testing.T) {
	t.Parallel()
	stack, err := stackversions.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"rust", "python", "bun"} {
		t.Run(lang, func(t *testing.T) {
			t.Parallel()
			in := input(t, config, "scanner", "--lang", lang, "--port", "9001")
			out, err := generator(t).Run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			files := out.Plan.FS()
			docker, err := fs.ReadFile(files, services.Dockerfile("scanner"))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"ENV PORT=9001", "EXPOSE 9001"}
			switch lang {
			case "rust":
				want = append(want, "FROM "+stack.Images["rust"].Ref()+" AS build", "FROM "+stack.Images["distroless-static-debian13"].Ref(), "cargo build --release --locked", "USER nonroot", `ENTRYPOINT ["/service"]`)
			case "bun":
				want = append(want, "FROM "+stack.Images["oven-bun-slim"].Ref()+" AS deps", "FROM "+stack.Images["oven-bun-slim"].Ref()+"\n", "bun install --frozen-lockfile --production --ignore-scripts", "USER bun", `CMD ["bun","src/main.ts"]`)
			case "python":
				want = append(want, "FROM "+stack.Images["python"].Ref(), "COPY --from="+stack.Images["uv"].Ref()+" /uv /bin/uv", "uv sync --locked --no-dev", "USER service", `"--port", "9001"`)
			default:
				t.Fatalf("unexpected language %q", lang)
			}
			for _, fragment := range want {
				if !strings.Contains(string(docker), fragment) {
					t.Errorf("Dockerfile does not contain %q", fragment)
				}
			}
			readme, err := fs.ReadFile(files, services.ContextDir("scanner")+"/README.md")
			if err != nil {
				t.Fatal(err)
			}
			for _, fragment := range []string{"# scanner", "belongs to todo", "9001"} {
				if !strings.Contains(string(readme), fragment) {
					t.Errorf("README does not contain %q", fragment)
				}
			}
		})
	}
}

func TestBuiltinTemplatesRenderAllActions(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"rust", "python", "bun"} {
		t.Run(lang, func(t *testing.T) {
			t.Parallel()
			out, err := generator(t).Run(t.Context(), input(t, config, "scanner", "--lang", lang))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range out.Plan.Files {
				if strings.Contains(string(file.Data), "{{") {
					t.Errorf("generated file %s contains an unexpanded template action", file.Path)
				}
			}
		})
	}
}

func TestTemplateRustTelemetryRenders(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ocr", "scanner"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := generator(t).Run(t.Context(), input(t, config, name, "--lang", "rust"))
			if err != nil {
				t.Fatal(err)
			}
			files := out.Plan.FS()
			data, err := fs.ReadFile(files, services.ContextDir(name)+"/src/telemetry.rs")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), `"todo-`+name+`"`) {
				t.Fatal("telemetry has no rendered service name")
			}
			if strings.Contains(string(data), "{{") {
				t.Fatal("telemetry contains an unexpanded template action")
			}
			main, err := fs.ReadFile(files, services.ContextDir(name)+"/src/main.rs")
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"alloy", "4318", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES"} {
				if strings.Contains(string(main), forbidden) {
					t.Fatalf("main.rs contains %q", forbidden)
				}
			}
		})
	}
}

func TestTemplatePythonTelemetryRenders(t *testing.T) {
	t.Parallel()
	out, err := generator(t).Run(t.Context(), input(t, config, "ocr", "--lang", "python"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(out.Plan.FS(), services.ContextDir("ocr")+"/service/telemetry.py"); err != nil {
		t.Fatal(err)
	}
}

// TestBunTemplateNoNode proves that the bun service never calls Node (ADR 0039 section 12.10.1).
// The word node may occur only as a module specifier (node:test), in node_modules, and in the
// line of the Dockerfile that removes the Node fallback of the bun image. The word scan skips
// bun.lock: it names the type package @types/node, a dependency of bun-types, and no binary.
func TestBunTemplateNoNode(t *testing.T) {
	t.Parallel()
	out, err := generator(t).Run(t.Context(), input(t, config, "scanner", "--lang", "bun"))
	if err != nil {
		t.Fatal(err)
	}
	const removeFallback = "RUN rm -f /usr/local/bun-node-fallback-bin/node"
	nodeWord := regexp.MustCompile(`\bnode\b`)
	for _, file := range out.Plan.Files {
		if file.Path == "spinup.toml" {
			continue
		}
		lockfile := file.Path == services.ContextDir("scanner")+"/bun.lock"
		for i, line := range strings.Split(string(file.Data), "\n") {
			for _, word := range []string{"npm", "corepack"} { // npm also matches every longer npm tool name
				if strings.Contains(line, word) {
					t.Errorf("%s:%d holds %q: %s", file.Path, i+1, word, line)
				}
			}
			if lockfile || line == removeFallback && file.Path == services.Dockerfile("scanner") {
				continue
			}
			for _, loc := range nodeWord.FindAllStringIndex(line, -1) {
				if loc[1] < len(line) && line[loc[1]] == ':' {
					continue // a module specifier such as node:test
				}
				t.Errorf("%s:%d holds the word node: %s", file.Path, i+1, line)
			}
		}
	}
	docker, err := fs.ReadFile(out.Plan.FS(), services.Dockerfile("scanner"))
	if err != nil {
		t.Fatal(err)
	}
	stages := strings.Split(string(docker), "\nFROM ")
	if len(stages) != 3 {
		t.Fatalf("Dockerfile has %d stages, want 2:\n%s", len(stages)-1, docker)
	}
	final := stages[2]
	for _, want := range []string{removeFallback, "USER bun", `CMD ["bun","src/main.ts"]`, "ENV BUN_RUNTIME_TRANSPILER_CACHE_PATH=0"} {
		if !strings.Contains(final, want+"\n") {
			t.Errorf("the final stage does not hold %q:\n%s", want, final)
		}
	}
}
