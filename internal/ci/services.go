package ci

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	spexec "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// MatrixEntry identifies a service and its detected language.
type MatrixEntry struct {
	// Name is the name declared in spinup.toml.
	Name string `json:"name"`
	// Lang is rust, python, bun, or none.
	Lang string `json:"lang"`
}

// MatrixDoc describes the services for a GitHub Actions matrix.
type MatrixDoc struct {
	// Include follows the declaration order in spinup.toml. An empty list encodes as [].
	Include []MatrixEntry `json:"include"`
}

// serviceLanguages defines detection precedence and the required manifest files.
// Add each language here so detection remains consistent for every caller.
var serviceLanguages = []struct {
	name  string
	files []string
}{
	{"rust", []string{"Cargo.toml"}},
	{"python", []string{"pyproject.toml", "uv.lock"}},
	{"bun", []string{"package.json", "bun.lock"}},
}

// DetectLang returns rust, python, bun, or none from the manifests in dir.
// Missing manifests and directories do not identify a language.
func DetectLang(dir string) string {
	for _, language := range serviceLanguages {
		match := true
		for _, file := range language.files {
			info, err := os.Stat(filepath.Join(dir, file))
			if err != nil || !info.Mode().IsRegular() {
				match = false
				break
			}
		}
		if match {
			return language.name
		}
	}
	return "none"
}

// Matrix loads the declared services and detects their languages in declaration order.
func Matrix(root string) (MatrixDoc, error) {
	config, err := project.Load(root)
	if err != nil {
		return MatrixDoc{}, &ui.Error{What: "Cannot list services", Why: err.Error(), Try: "check spinup.toml and run spinup ci services again", Err: err}
	}
	doc := MatrixDoc{Include: make([]MatrixEntry, 0, len(config.Services))}
	for _, service := range config.Services {
		if err := services.ValidName(service.Name); err != nil {
			return MatrixDoc{}, &ui.Error{What: "Cannot list services", Why: err.Error(), Try: "correct the service name in spinup.toml", Err: err}
		}
		dir := filepath.Join(root, filepath.FromSlash(services.ContextDir(service.Name)))
		lang := DetectLang(dir)
		if lang == "none" && legacyPackageService(dir) {
			return MatrixDoc{}, &ui.Error{What: "Cannot list services", Why: legacyPackageWhy(service.Name), Try: legacyPackageTry}
		}
		doc.Include = append(doc.Include, MatrixEntry{
			Name: service.Name,
			Lang: lang,
		})
	}
	return doc, nil
}

// VariantPDF is the variant of a Python service that renders PDF files with WeasyPrint (ADR 0026).
const VariantPDF = "pdf"

// pdfPackages are the Debian packages that WeasyPrint needs (ADR 0026 decision 4.2).
const pdfPackages = "libpango-1.0-0 libpangoft2-1.0-0 libharfbuzz-subset0 fontconfig fonts-dejavu-core fonts-liberation"

// DetectVariant returns VariantPDF when the pyproject.toml in dir names the weasyprint
// package, and "" otherwise. A missing or unreadable manifest gives "".
func DetectVariant(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "pyproject.toml"))
	if err != nil {
		return ""
	}
	var manifest struct {
		Project struct {
			Dependencies []string `toml:"dependencies"`
		} `toml:"project"`
	}
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return ""
	}
	for _, dep := range manifest.Project.Dependencies {
		// A PEP 508 requirement starts with the name. A space, a version operator, an
		// extra, a marker, or a URL ends it.
		name, _, _ := strings.Cut(dep, ";")
		if end := strings.IndexAny(name, " \t<>=!~[(@"); end >= 0 {
			name = name[:end]
		}
		if strings.EqualFold(name, "weasyprint") {
			return VariantPDF
		}
	}
	return ""
}

// TestDockerfile renders a test image from the supplied stack pins without reading files.
// Bun checks for the optional typecheck script inside the image.
func TestDockerfile(lang string, stack *stackversions.Stack) (string, error) {
	return TestDockerfileFor(lang, "", stack)
}

// TestDockerfileFor renders a test image like TestDockerfile for a template variant.
// The variant VariantPDF adds the Debian packages of WeasyPrint to a Python image.
// Any other variant gives the output of TestDockerfile.
func TestDockerfileFor(lang, variant string, stack *stackversions.Stack) (string, error) {
	if variant == VariantPDF && lang != "python" {
		return "", &ui.Error{What: "Cannot render service tests", Why: fmt.Sprintf("the variant pdf needs python, got %q", lang), Try: "use the variant pdf only for a Python service"}
	}
	if stack == nil {
		return "", &ui.Error{What: "Cannot render service tests", Why: "the stack pins are missing", Try: "supply the stack pins"}
	}
	var images []string
	switch lang {
	case "rust":
		images = []string{"rust"}
	case "python":
		images = []string{"python", "uv"}
	case "bun":
		images = []string{"oven-bun-slim"}
	default:
		return "", &ui.Error{What: "Cannot render service tests", Why: fmt.Sprintf("language %q has no test Dockerfile", lang), Try: "use rust, python, or bun"}
	}
	refs := make([]string, 0, len(images))
	for _, name := range images {
		image, err := stack.Image(name)
		if err != nil {
			return "", &ui.Error{What: "Cannot render service tests", Why: err.Error(), Try: "supply the pinned " + name + " image", Err: err}
		}
		refs = append(refs, image.Ref())
	}
	switch lang {
	case "rust":
		return fmt.Sprintf("FROM %s\nWORKDIR /app\nCOPY . .\nRUN cargo test --locked\n", refs[0]), nil
	case "python":
		apt := ""
		if variant == VariantPDF {
			apt = "RUN apt-get update && apt-get install -y --no-install-recommends " + pdfPackages + " && rm -rf /var/lib/apt/lists/*\n"
		}
		return fmt.Sprintf("FROM %s\n%sCOPY --from=%s /uv /bin/uv\nWORKDIR /app\nCOPY . .\nRUN uv sync --locked\nRUN uv run python -m pytest\n", refs[0], apt, refs[1]), nil
	default: // bun
		return fmt.Sprintf(`FROM %s
WORKDIR /app
COPY . .
RUN bun install --frozen-lockfile
RUN bun test
RUN if bun -e 'process.exit(Object.hasOwn(require("./package.json").scripts ?? {}, "typecheck") ? 0 : 1)'; then bun --bun run typecheck; fi
`, refs[0]), nil
	}
}

// TestServiceOptions controls service test execution and output.
type TestServiceOptions struct {
	// DryRun prints only the Dockerfile and does not execute Docker.
	DryRun bool
	// Out receives the Dockerfile, test output, or a note when no tests are detected.
	// A nil writer discards output.
	Out io.Writer
	// ErrOut receives Docker diagnostics. A nil writer discards diagnostics.
	ErrOut io.Writer
	// Stack overrides the embedded stack pins when it is not nil.
	Stack *stackversions.Stack
}

// TestService runs a declared service's tests with a Dockerfile supplied on stdin.
// It never writes to the project. A nil runner uses exec.OSRunner.
func TestService(ctx context.Context, runner spexec.Runner, root, name string, opts TestServiceOptions) error {
	config, err := project.Load(root)
	if err != nil {
		return serviceTestError(name, err.Error(), "check spinup.toml and run spinup ci test-service again", err)
	}
	found := false
	for _, service := range config.Services {
		if service.Name == name {
			found = true
			break
		}
	}
	if !found {
		return serviceTestError(name, "the service is not declared in spinup.toml", "run spinup ci services to list the declared services", nil)
	}
	if err := services.ValidName(name); err != nil {
		return serviceTestError(name, err.Error(), "correct the service name in spinup.toml", err)
	}
	contextDir := services.ContextDir(name)
	dir := filepath.Join(root, filepath.FromSlash(contextDir))
	info, err := os.Stat(dir)
	if err != nil {
		return serviceTestError(name, "cannot read the service directory: "+err.Error(), "restore "+contextDir+" and run spinup ci test-service again", err)
	}
	if !info.IsDir() {
		return serviceTestError(name, contextDir+" is not a directory", "restore the service directory "+contextDir, nil)
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	lang := DetectLang(dir)
	if lang == "none" && legacyPackageService(dir) {
		return serviceTestError(name, legacyPackageWhy(name), legacyPackageTry, nil)
	}
	if lang == "none" {
		if _, err := fmt.Fprintf(opts.Out, "Service %s: no tests detected\n", name); err != nil {
			return serviceTestError(name, err.Error(), "check the output destination", err)
		}
		return nil
	}
	if opts.Stack == nil {
		opts.Stack, err = stackversions.Load()
		if err != nil {
			return serviceTestError(name, err.Error(), "check the embedded stack pins", err)
		}
	}
	variant := ""
	if lang == "python" {
		variant = DetectVariant(dir)
	}
	dockerfile, err := TestDockerfileFor(lang, variant, opts.Stack)
	if err != nil {
		return err
	}
	if opts.DryRun {
		if _, err := io.WriteString(opts.Out, dockerfile); err != nil {
			return serviceTestError(name, err.Error(), "check the output destination", err)
		}
		return nil
	}
	if runner == nil {
		runner = spexec.OSRunner{}
	}
	result, err := runner.Run(ctx, spexec.Cmd{
		Name: "docker", Args: []string{"build", "-f", "-", contextDir}, Dir: root,
		Stdin: strings.NewReader(dockerfile), Stdout: opts.Out, Stderr: opts.ErrOut,
	})
	if err != nil {
		return serviceTestError(name, err.Error(), "check Docker and the test output, then run spinup ci test-service again", err)
	}
	if result.ExitCode != 0 {
		return serviceTestError(name, fmt.Sprintf("docker build returned exit code %d", result.ExitCode), "correct the test failures and run spinup ci test-service again", nil)
	}
	return nil
}

// legacyPackageService reports a service directory with package.json and no bun.lock.
// Before ADR 0041, spinup tested such a service with other JavaScript tools. Now it fails, so that
// CI does not skip the tests of an old service in silence. The callers use it only when
// DetectLang finds no language: a Rust or Python service can also hold a package.json.
func legacyPackageService(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "package.json"))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "bun.lock"))
	return err != nil
}

func legacyPackageWhy(name string) string {
	return fmt.Sprintf("%s has package.json and no bun.lock, and spinup no longer tests a service with Node", services.ContextDir(name))
}

const legacyPackageTry = "move the service to bun and commit its bun.lock (see spinup g service <name> --lang bun), and read docs/upgrade/remove-node.md"

func serviceTestError(name, why, try string, err error) error {
	return &ui.Error{What: fmt.Sprintf("Cannot test service %q", name), Why: why, Try: try, Err: err}
}
