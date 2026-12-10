package modules

import (
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/render"
	"github.com/stopyellingatme/spinup/internal/templates"
)

func TestSelectLLM(t *testing.T) {
	t.Parallel()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web", "auth", "jobs"}
	lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "db_version": "18"}
	got, err := Select(t.Context(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: templates.Embedded(), Names: []string{"llm"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Added, ",") != "llm" || len(got.Required) != 0 {
		t.Fatalf("selection=%+v", got)
	}
	if _, ok := embedPageSources["llm"]; ok {
		t.Error("the llm module has an embed page, and ADR 0053 section 10.1 gives it none")
	}
	m, ok := Get("llm")
	if !ok || strings.Join(m.Requires, ",") != "auth,jobs" {
		t.Fatalf("Get(llm)=%+v, %v", m, ok)
	}
}

func TestLLMNextSteps(t *testing.T) {
	t.Parallel()
	steps := LLMNextSteps()
	// The steps start with the review rule of ADR 0044 section 11.5 for both main.go files.
	first, _, _ := strings.Cut(steps, "\n")
	for _, want := range []string{"api/cmd/api/main.go", "api/cmd/worker/main.go", "only what is missing"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line %q has no %q", first, want)
		}
	}
	for _, want := range []string{
		`appllm "<module>/api/internal/llm"`,
		"llmSvc, err := appllm.New(pool, cfg)",
		"_ = llmSvc",
		"llmSvc.Work(w)",
		"LLM_API_KEY",
		"LLM_MODEL",
		"spinup db migrate",
		"00024_llm_usage.sql",
		"api/internal/llm/llm.go",
		"WithTenantLimit",
		"api/cmd/fakes/main.go",
		`devfakes.Fake{Name: "anthropic", Handler: llmfake.New(llmfake.Options{Key: anthropic.DevKey, Models: []string{anthropic.DevModel}}).Handler()}`,
		render.DocsBase + "build/llm.md",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The owner reviews the merge. The steps never ask for a paste with no check, they do not
	// say that module add leaves main.go alone, and they name no model of the vendor.
	for _, gone := range []string{"paste", "Paste", "does not change main.go", "leaves main.go", "leaves the main.go", "claude-", "sonnet", "opus", "haiku"} {
		if strings.Contains(steps, gone) {
			t.Errorf("the next steps hold %q", gone)
		}
	}
	// The pack has no doctor check (ADR 0053 section 10.1).
	if strings.Contains(steps, "llm-wired") {
		t.Error("the next steps name a doctor check of the module")
	}
	for _, line := range strings.Split(strings.TrimSuffix(steps, "\n"), "\n") {
		if !strings.HasPrefix(line, "Next: ") && !strings.HasPrefix(line, " ") {
			t.Errorf("the line %q is not a Next: line or an indented line", line)
		}
	}
}
