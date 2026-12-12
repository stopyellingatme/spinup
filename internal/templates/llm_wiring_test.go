package templates_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// llmSharedLines are the lines of ADR 0053 section 10.3 in both main.go files.
var llmSharedLines = []string{
	`appllm "example.com/todo/api/internal/llm"`,
	"llmSvc, err := appllm.New(pool, cfg)",
}

// llmAPILines are the lines of the API only. The API passes the service to no code yet.
var llmAPILines = []string{"_ = llmSvc"}

// llmWorkerLines are the lines of the worker only.
var llmWorkerLines = []string{"llmSvc.Work(w)"}

// llmVendorModel matches a model name of the vendor. No template and no docs block holds one
// (ADR 0053 section 4.3).
var llmVendorModel = regexp.MustCompile(`(?i)\bclaude-[a-z0-9]|\b(?:sonnet|opus|haiku)\b`)

// TestLLMWiring checks the branches of ADR 0053 section 10.3 in the two main.go files and the
// scaffold file of section 10.2.
func TestLLMWiring(t *testing.T) {
	t.Parallel()
	all := testutil.RenderPack(t, llmPacks, webAppAnswers(llmModules))
	api := smsRead(t, all, "api/cmd/api/main.go")
	worker := smsRead(t, all, "api/cmd/worker/main.go")
	for _, tc := range []struct {
		name, src string
		lines     []string
		unwanted  []string
	}{
		{"api/cmd/api/main.go", api, append(slices.Clone(llmSharedLines), llmAPILines...), llmWorkerLines},
		{"api/cmd/worker/main.go", worker, append(slices.Clone(llmSharedLines), llmWorkerLines...), llmAPILines},
	} {
		for _, want := range tc.lines {
			if got := strings.Count(tc.src, want); got != 1 {
				t.Errorf("%s holds %q %d times, want 1", tc.name, want, got)
			}
		}
		for _, unwanted := range append(tc.unwanted, "llmfake", "kit/x/llm\"", "kit/x/llm/anthropic") {
			if strings.Contains(tc.src, unwanted) {
				t.Errorf("%s holds %q", tc.name, unwanted)
			}
		}
		if llmVendorModel.MatchString(tc.src) {
			t.Errorf("%s holds a model name of the vendor", tc.name)
		}
		file := smsParse(t, tc.name, tc.src)
		// The service is built with no condition, so a call with no key returns ErrNotConfigured.
		if cond := smsEnclosingIf(file, "appllm", "New"); cond != "" {
			t.Errorf("%s calls appllm.New under the condition %q", tc.name, cond)
		}
	}
	if cond := smsEnclosingIf(smsParse(t, "worker", worker), "llmSvc", "Work"); cond != "" {
		t.Errorf("the worker registers the prune job under the condition %q", cond)
	}
	// The worker builds the service before the jobs of the app, so Deps can take it.
	newAt, registerAt := strings.Index(worker, "appllm.New(pool, cfg)"), strings.Index(worker, "jobsapp.Register(w, jobsapp.Deps{")
	if newAt < 0 || registerAt < 0 || newAt > registerAt {
		t.Error("the worker does not build the service before jobsapp.Register")
	}
	if !strings.Contains(worker, "func newWorker(pool *pgxpool.Pool, logger *slog.Logger, cfg config.Base) (*jobs.Worker, error) {") {
		t.Error("newWorker does not get the configuration")
	}

	scaffold := smsRead(t, all, "api/internal/llm/llm.go")
	for _, want := range []string{
		"package llm",
		`kitllm "github.com/stopyellingatme/spinup/kit/x/llm"`,
		`"github.com/stopyellingatme/spinup/kit/x/llm/anthropic"`,
		"func New(pool *pgxpool.Pool, cfg config.Base) (*kitllm.Service, error) {",
		"var vendorEnv anthropic.Env",
		"config.Load(&vendorEnv)",
		"var llmEnv kitllm.Env",
		"config.Load(&llmEnv)",
		"llmEnv.Options()",
		"anthropic.New(cfg, vendorEnv)",
		"case errors.Is(err, kitllm.ErrNotConfigured):",
		"kitllm.WithTenantLimit(",
		"kitllm.New(pool, provider, options...)",
	} {
		if !strings.Contains(scaffold, want) {
			t.Errorf("api/internal/llm/llm.go has no %q", want)
		}
	}
	if strings.Contains(scaffold, "llmfake") {
		t.Error("api/internal/llm/llm.go imports the fake")
	}
	if llmVendorModel.MatchString(scaffold) {
		t.Error("api/internal/llm/llm.go holds a model name of the vendor")
	}
	// The warning for no key names the two variables and the docs page, and holds no value.
	warn := llmWarning(scaffold)
	for _, want := range []string{"LLM_API_KEY", "LLM_MODEL", "Try:", "build/llm.md"} {
		if !strings.Contains(warn, want) {
			t.Errorf("the warning %q has no %q", warn, want)
		}
	}
	if strings.Count(warn, `"`) != 2 {
		t.Errorf("the warning %q holds a value", warn)
	}
	file := smsParse(t, "api/internal/llm/llm.go", scaffold)
	// WithTenantLimit is in a comment: a new app uses LLM_MAX_TOKENS_PER_DAY for each tenant.
	if cond := smsEnclosingIf(file, "kitllm", "WithTenantLimit"); cond != "missing" {
		t.Error("api/internal/llm/llm.go calls WithTenantLimit in code, want only a comment")
	}
}

// TestLLMAbsent checks that a render with no llm module keeps the bytes of the golden trees
// (ADR 0053 section 10.5).
func TestLLMAbsent(t *testing.T) {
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
	sms := testutil.RenderPack(t, smsPacks, webAppAnswers(smsModules))
	for _, tc := range []struct {
		tree string
		fsys fs.FS
		name string
	}{
		{"billing", billing, "api/cmd/api/main.go"},
		{"billing", billing, "api/cmd/worker/main.go"},
		{"jobs", jobs, "api/cmd/api/main.go"},
		{"jobs", jobs, "api/cmd/worker/main.go"},
		{"sms", sms, "api/cmd/api/main.go"},
		{"sms", sms, "api/cmd/worker/main.go"},
	} {
		got := smsRead(t, tc.fsys, tc.name)
		if tc.tree != "jobs" && tc.name == "api/cmd/worker/main.go" && !strings.Contains(got, "tenantAdmin.Work(w)") {
			t.Error("the worker lacks lifecycle jobs")
		}
		if tc.tree == "jobs" {
			if got != golden(tc.tree, tc.name) {
				t.Errorf("%s differs from the golden tree %s", tc.name, tc.tree)
			}
		}
		if strings.Contains(got, "llm") {
			t.Errorf("%s of the tree %s holds a line of the llm module", tc.name, tc.tree)
		}
	}
	if _, err := fs.Stat(jobs, "api/internal/llm/llm.go"); err == nil {
		t.Error("a render without the module has api/internal/llm/llm.go")
	}
}

// TestLLMNoVendorModel checks that no file of the pack and no code block of the docs page names
// a model of the vendor, and that the docs page uses the dev model name (ADR 0053 section 12.5).
func TestLLMNoVendorModel(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "llm")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.WalkDir(pack.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(pack.FS, path)
		if err != nil {
			return err
		}
		if llmVendorModel.Match(data) {
			t.Errorf("the pack file %s names a model of the vendor", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(testutil.RepoRoot(t), "docs/build/llm.md"))
	if err != nil {
		t.Fatal(err)
	}
	if llmVendorModel.Match(page) {
		t.Error("docs/build/llm.md names a model of the vendor")
	}
	if !strings.Contains(string(page), "dev-model") {
		t.Error("docs/build/llm.md does not use the model name dev-model")
	}
}

// llmWarning returns the string literal of the warning for no key, quoted.
func llmWarning(src string) string {
	for line := range strings.SplitSeq(src, "\n") {
		if !strings.Contains(line, "Warn(") || !strings.Contains(line, "llm:") {
			continue
		}
		start := strings.Index(line, `"`)
		end := strings.LastIndex(line, `"`)
		if start < 0 || end <= start {
			return ""
		}
		return line[start : end+1]
	}
	return ""
}
