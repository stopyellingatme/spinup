package newapp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/ui"
)

type fakePrompter struct {
	keys    []string
	answers map[string]any
}

func (p *fakePrompter) Ask(_ context.Context, q templates.Question, value any) (any, error) {
	p.keys = append(p.keys, q.Key)
	if answer, ok := p.answers[q.Key]; ok {
		return answer, nil
	}
	return value, nil
}

func TestGenerateAndApply(t *testing.T) {
	t.Parallel()
	kit := t.TempDir()
	o := Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, NoGit: true, Version: "dev", KitReplace: kit, Answers: map[string]any{"module": "example.com/todo"}}
	result, err := Generate(context.Background(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Packs, []string{"base", "api", "ci", "deploy", "console"}) {
		t.Fatalf("packs=%q", result.Packs)
	}
	if _, err := os.Stat(result.Dir); !os.IsNotExist(err) {
		t.Fatal("generator wrote files")
	}
	var out, stderr bytes.Buffer
	if err := Apply(context.Background(), result, o, &run.Fake{}, ui.New(nil, &out, &stderr, ui.Options{})); err != nil {
		t.Fatal(err)
	}
	lock, err := manifest.Load(filepath.Join(result.Dir, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Validate(); err != nil {
		t.Fatal(err)
	}
	if lock.Kit.Version != "v0.1.0" || lock.TemplateVersion != "0.0.0-dev" || lock.BehaviorVersion != 1 || len(lock.StackVersions) == 0 {
		t.Fatalf("lock=%#v", lock)
	}
	for name, entry := range lock.Files {
		data, err := os.ReadFile(filepath.Join(result.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if manifest.Hash(data) != entry.Hash {
			t.Errorf("hash differs: %s", name)
		}
	}
	if lock.Files["api/cmd/api/main.go"].Class != manifest.Scaffold {
		t.Fatal("main class")
	}
	if _, ok := lock.Files[".env"]; ok {
		t.Fatal("env is tracked")
	}
	if _, err := os.Stat(filepath.Join(result.Dir, ".env")); err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join(result.Dir, "api/go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), "replace github.com/stopyellingatme/spinup/kit => "+kit) {
		t.Fatal(string(mod))
	}
	if !strings.Contains(out.String(), "Created todo (") || !strings.Contains(out.String(), "Next:") {
		t.Fatal(out.String())
	}
	for _, want := range []string{
		"spinup doctor",
		"spinup dev",
		"API      http://localhost:8080",
		"Mailpit  http://localhost:8025",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("next steps omit %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "cd web && bun install") {
		t.Fatalf("API-only next steps install web dependencies:\n%s", out.String())
	}
	if _, err := Generate(context.Background(), o, nil); err == nil {
		t.Fatal("accepted occupied directory")
	}
}

func TestConsoleDefaultSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		apiOnly bool
		answers map[string]any
		want    []string
	}{
		{"web default", false, nil, []string{"ci", "deploy", "console"}},
		{"API default", true, nil, []string{"ci", "deploy", "console"}},
		{"explicit omission", false, map[string]any{"modules": "ci,deploy"}, []string{"ci", "deploy"}},
		{"API explicit console", true, map[string]any{"modules": "deploy,console"}, []string{"deploy", "console"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]any{"module": "example.com/todo"}
			for key, value := range tc.answers {
				answers[key] = value
			}
			result, err := Generate(t.Context(), Options{Name: "todo", Dir: t.TempDir(), APIOnly: tc.apiOnly, Answers: answers}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(result.Lock.Answers["modules"], tc.want) {
				t.Fatalf("modules = %v, want %v", result.Lock.Answers["modules"], tc.want)
			}
			wantConsole := slices.Contains(tc.want, "console")
			if slices.Contains(result.Packs, "console") != wantConsole || slices.Contains(result.Lock.Packs, "console") != wantConsole {
				t.Fatalf("console selection differs: packs=%v, lock=%v", result.Packs, result.Lock.Packs)
			}
			if !slices.Contains(result.Packs, "deploy") || slices.Contains(result.Packs, "web") == tc.apiOnly {
				t.Fatalf("incorrect dependencies: %v", result.Packs)
			}
			for _, file := range result.Plan.Files {
				if file.Path != "spinup.toml" {
					continue
				}
				cfg, err := project.Parse(file.Data)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(cfg.Modules, tc.want) {
					t.Fatalf("rendered modules = %v, want %v", cfg.Modules, tc.want)
				}
				return
			}
			t.Fatal("spinup.toml is missing from the plan")
		})
	}
}

func TestApplyPrintsWebNextSteps(t *testing.T) {
	t.Parallel()
	o := Options{Name: "todo", Dir: t.TempDir(), NoGit: true, Answers: map[string]any{"module": "example.com/todo"}}
	result, err := Generate(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := Apply(t.Context(), result, o, &run.Fake{}, ui.New(nil, &out, &stderr, ui.Options{})); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cd web && bun install",
		"App      http://localhost:5173",
		"API      http://localhost:8080",
		"Mailpit  http://localhost:8025",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("next steps omit %q:\n%s", want, out.String())
		}
	}
}

func TestNextStepsIncludeWebInstallForEmbed(t *testing.T) {
	t.Parallel()
	o := Options{Name: "todo", Dir: t.TempDir(), Answers: map[string]any{"module": "example.com/todo"}}
	result, err := Generate(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	steps := nextSteps(result, o.Name)
	if !slices.Contains(steps, "cd web && bun install") {
		t.Fatalf("embed next steps omit web dependencies: %q", steps)
	}
}

func TestGenerateErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		api     bool
		modules string
		want    string
	}{
		{"unknown", true, "nope", "ci"}, {"base module", true, "base", "available modules"}, {"unsafe name", true, "ci", "app_name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := "todo"
			if tc.name == "unsafe name" {
				name = "../todo"
			}
			_, err := Generate(context.Background(), Options{Name: name, Dir: t.TempDir(), APIOnly: tc.api, Answers: map[string]any{"modules": tc.modules}}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestQuestionsAndPrompt(t *testing.T) {
	t.Parallel()
	p := &fakePrompter{}
	o := Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, Interactive: true, Answers: map[string]any{"module": "example.com/todo"}}
	if _, err := Generate(context.Background(), o, p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.keys, []string{"modules", "db_version", "agent_guidance", "ci_deploy_on_push"}) {
		t.Fatalf("prompt keys=%q", p.keys)
	}
}

func TestModuleQuestionsOnlyForSelectedPacks(t *testing.T) {
	t.Parallel()
	p := &fakePrompter{answers: map[string]any{"modules": "deploy,monitoring", "monitoring_profile": "full"}}
	o := Options{Name: "todo", Dir: t.TempDir(), Interactive: true, Answers: map[string]any{"module": "example.com/todo"}}
	result, err := Generate(context.Background(), o, p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.keys, "monitoring_profile") {
		t.Fatalf("prompt keys=%q, want monitoring_profile", p.keys)
	}
	if got := result.Lock.Answers["monitoring_profile"]; got != "full" {
		t.Fatalf("monitoring_profile=%v", got)
	}
}

func TestOrderPacks(t *testing.T) {
	t.Parallel()
	packs := map[string]*templates.Pack{"base": {Name: "base"}, "api": {Name: "api", Requires: []string{"base"}}, "ci": {Name: "ci"}}
	ordered, err := orderPacks(packs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range ordered {
		names = append(names, p.Name)
	}
	if !reflect.DeepEqual(names, []string{"base", "api", "ci"}) {
		t.Fatal(names)
	}
	packs["base"].Requires = []string{"api"}
	if _, err := orderPacks(packs); err == nil {
		t.Fatal("accepted cycle")
	}
	packs["base"].Requires = []string{"missing"}
	if _, err := orderPacks(packs); err == nil {
		t.Fatal("accepted missing pack")
	}
}

func TestTargetChecks(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"empty", "file", "nonempty", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			target := filepath.Join(dir, "todo")
			switch kind {
			case "empty":
				if err := os.Mkdir(target, 0755); err != nil {
					t.Fatal(err)
				}
			case "file":
				if err := os.WriteFile(target, nil, 0644); err != nil {
					t.Fatal(err)
				}
			case "nonempty":
				if err := os.Mkdir(target, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "keep"), nil, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(t.TempDir(), target); err != nil {
					t.Skip(err)
				}
			}
			_, err := Generate(context.Background(), Options{Name: "todo", Dir: dir, APIOnly: true}, nil)
			if (err == nil) != (kind == "empty") {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestDryRunAndGitFailure(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		t.Run(map[bool]string{true: "dry", false: "git failure"}[dry], func(t *testing.T) {
			t.Parallel()
			o := Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, DryRun: dry, Version: "v0.1.0"}
			result, err := Generate(context.Background(), o, nil)
			if err != nil {
				t.Fatal(err)
			}
			fake := &run.Fake{}
			if !dry {
				fake.Expect("git", "init", "-b", "main")
				fake.Expect("git", "add", "-A")
				fake.Expect("git", "commit", "-m", "Initial commit from spinup v0.1.0").Return("", "no identity", 1)
			}
			var out bytes.Buffer
			if err := Apply(context.Background(), result, o, fake, ui.New(nil, &out, &out, ui.Options{})); err != nil {
				t.Fatal(err)
			}
			fake.AssertDone(t)
			if dry {
				if _, err := os.Stat(result.Dir); !os.IsNotExist(err) {
					t.Fatal("dry-run wrote directory")
				}
			} else if !strings.Contains(out.String(), "Warning:") {
				t.Fatal(out.String())
			}
		})
	}
}

func TestTemplateVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ version, want string }{
		{"dev", "0.0.0-dev"}, {"branch-sha", "0.0.0-dev"}, {"1.2.3", "1.2.3"}, {"v1.2.3-rc.1+build.4", "v1.2.3-rc.1+build.4"}, {"1.2.3-01", "0.0.0-dev"}, {"01.2.3", "0.0.0-dev"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			t.Parallel()
			if got := templateVersion(tc.version); got != tc.want {
				t.Fatalf("version=%s, want %s", got, tc.want)
			}
		})
	}
}

func TestMissingAnswerWithoutTerminal(t *testing.T) {
	t.Parallel()
	p := &fakePrompter{}
	_, _, err := completeAnswers(context.Background(), Options{Name: "todo"}, []templates.Question{{Key: "required_value", Type: "string"}}, p)
	if err == nil || !strings.Contains(err.Error(), "--required-value") {
		t.Fatalf("error=%v", err)
	}
	if len(p.keys) != 0 {
		t.Fatalf("prompted: %q", p.keys)
	}
}

func TestLockDeterminismAndModuleSelection(t *testing.T) {
	t.Parallel()
	o := Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, Answers: map[string]any{"modules": ""}}
	a, err := Generate(context.Background(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(context.Background(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	one, err := a.Lock.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	two, err := b.Lock.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(one, two) || !reflect.DeepEqual(a.Plan, b.Plan) {
		t.Fatal("generation is not deterministic")
	}
	if !reflect.DeepEqual(a.Packs, []string{"base", "api"}) {
		t.Fatalf("packs=%q", a.Packs)
	}
	if len(a.Warnings) != 1 || !strings.Contains(a.Warnings[0], "--module") {
		t.Fatalf("warnings=%q", a.Warnings)
	}
}

func TestEnvironmentIsNotOverwritten(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	want := []byte("DATABASE_URL=keep\n")
	for name, data := range map[string][]byte{".env": want, ".env.example": []byte("DATABASE_URL=new\n")} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyEnvironment(root); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("env=%q", got)
	}
}

func TestPromptAnswersAndFlagPrecedence(t *testing.T) {
	t.Parallel()
	for _, interactive := range []bool{false, true} {
		t.Run(map[bool]string{true: "interactive", false: "defaults"}[interactive], func(t *testing.T) {
			t.Parallel()
			p := &fakePrompter{answers: map[string]any{"enabled": false, "mode": "lite", "module": "wrong.example/test"}}
			questions := []templates.Question{{Key: "module", Type: "string"}, {Key: "enabled", Type: "bool", Default: "true"}, {Key: "mode", Type: "enum", Choices: []string{"full", "lite"}, Default: "full"}}
			answers, _, err := completeAnswers(context.Background(), Options{Name: "todo", Interactive: interactive, Answers: map[string]any{"module": "example.com/todo"}}, questions, p)
			if err != nil {
				t.Fatal(err)
			}
			if answers["module"] != "example.com/todo" {
				t.Fatal("prompt replaced explicit flag")
			}
			if interactive {
				if answers["enabled"] != false || answers["mode"] != "lite" || !reflect.DeepEqual(p.keys, []string{"enabled", "mode"}) {
					t.Fatalf("answers=%v, prompts=%q", answers, p.keys)
				}
			} else if answers["enabled"] != true || answers["mode"] != "full" || len(p.keys) != 0 {
				t.Fatalf("answers=%v, prompts=%q", answers, p.keys)
			}
		})
	}
}

func TestGenerateRecordsPacks(t *testing.T) {
	t.Parallel()
	result, err := Generate(context.Background(), Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, Answers: map[string]any{"module": "example.com/todo", "modules": "ci"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(result.Lock.Packs, ","); got != "base,api,ci" {
		t.Fatalf("lock packs = %q, want base,api,ci", got)
	}
}

func TestGenerateDropsUnselectedAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		apiOnly          bool
		modules, dropped string
		value            any
	}{
		{"monitoring", false, "ci,deploy", "monitoring_profile", "full"},
		{"web", true, "ci,deploy", "shadcn_registry", "1.8.0"},
		{"unknown", true, "ci", "unknown_answer", "ignored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]any{"module": "example.com/todo", "modules": tc.modules, tc.dropped: tc.value}
			result, err := Generate(context.Background(), Options{
				Name: "todo", Dir: t.TempDir(), APIOnly: tc.apiOnly,
				Answers: answers,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := result.Lock.Answers[tc.dropped]; ok {
				t.Errorf("unselected answer retained: %s", tc.dropped)
			}
			for key, want := range map[string]any{"app_name": "todo", "module": "example.com/todo", "db_version": "18"} {
				if result.Lock.Answers[key] != want {
					t.Errorf("base answer %s = %v, want %v", key, result.Lock.Answers[key], want)
				}
			}
			for _, file := range result.Plan.Files {
				if file.Path == "spinup.toml" && strings.Contains(string(file.Data), `profile = "full"`) {
					t.Error("unselected monitoring configuration rendered")
				}
				if file.Path == "deploy/compose.yml" && strings.Contains(string(file.Data), "OTEL_") {
					t.Error("unselected monitoring environment rendered")
				}
				if tc.apiOnly && file.Path == "deploy/compose.yml" && strings.Contains(string(file.Data), "WEB_IMAGE") {
					t.Error("unselected web service rendered")
				}
			}
		})
	}
}

func TestCIWorkflowSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, modules string
		apiOnly       bool
		wantCI, web   bool
	}{
		{"api", "ci", true, true, false},
		{"web", "ci", false, true, true},
		{"web without ci", "deploy", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]any{"module": "example.com/todo", "modules": tc.modules}
			result, err := Generate(context.Background(), Options{
				Name: "todo", Dir: t.TempDir(), APIOnly: tc.apiOnly,
				Answers: answers,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var ciJob, e2e bool
			for _, file := range result.Plan.Files {
				switch file.Path {
				case ".github/workflows/ci.yml":
					ciJob = true
					if strings.Contains(string(file.Data), "\n  web:\n") != tc.web {
						t.Error("CI web job does not match the selected web pack")
					}
				case ".github/workflows/e2e.yml":
					e2e = true
					if file.Class != "managed" || !strings.HasPrefix(file.Template, "web/") {
						t.Errorf("e2e ownership: %+v", file)
					}
				}
			}
			if ciJob != tc.wantCI || e2e != (tc.wantCI && tc.web) {
				t.Errorf("CI=%v, e2e=%v, want CI=%v, web=%v", ciJob, e2e, tc.wantCI, tc.web)
			}
		})
	}
}

// TestEmbedModules checks the browser pages of the modules at creation (ADR 0039, section 11.9.4).
func TestEmbedModules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, modules string
		want          []string
		err           string
	}{
		{name: "auth", modules: "auth", want: []string{"web/src/routes/login/+page.ts", "web/src/lib/session.svelte.ts"}},
		{name: "flags with auth", modules: "auth,flags", want: []string{"web/src/lib/flags-admin.ts", "web/src/routes/admin/flags/+page.ts"}},
		{name: "live with auth", modules: "auth,live", want: []string{"web/src/lib/live.svelte.ts", "api/internal/live/live.go"}},
		{name: "live alone", modules: "live", err: `pack "live" requires missing pack "auth"`},
		{name: "apikeys", modules: "auth,apikeys", want: []string{"web/src/routes/settings/api-keys/+page.ts", "web/src/routes/admin/apikeys/+page.ts"}},
		{name: "billing", modules: "auth,jobs,billing", want: []string{"web/src/routes/pricing/+page.ts", "web/src/routes/settings/billing/+page.ts"}},
		{name: "audit", modules: "auth,audit", want: []string{"api/db/kit/00006_audit_events.sql", "web/src/lib/components/app/history-list.svelte"}},
		{name: "mcp before apikeys", modules: "mcp,auth,apikeys", want: []string{"api/internal/mcp/server.go", "api/internal/mcp/tools_gen.go", "api/internal/mcp/whoami.go", "web/src/routes/settings/api-keys/+page.ts"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := Generate(t.Context(), Options{Name: "demo", Dir: t.TempDir(), Answers: map[string]any{"module": "example.com/demo", "modules": tc.modules}}, nil)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("Generate error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			paths := map[string]bool{}
			for _, file := range result.Plan.Files {
				paths[file.Path] = true
				if strings.HasSuffix(file.Path, "+page.server.ts") {
					t.Errorf("plan holds the removed server page %s", file.Path)
				}
			}
			for _, path := range tc.want {
				if !paths[path] {
					t.Errorf("plan lacks %s", path)
				}
			}
			for _, path := range []string{"web/src/hooks.server.ts", "web/src/routes/login/+page.server.ts", "web/src/lib/server/auth.ts", "web/src/routes/logout/+page.server.ts"} {
				if paths[path] {
					t.Errorf("plan holds the removed server file %s", path)
				}
			}
		})
	}
}

func TestCatalogReturnsIndependentPacks(t *testing.T) {
	first, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	second, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) == 0 || len(first[0].Files) == 0 {
		t.Fatal("catalog has no files")
	}
	first[0].Name = "changed"
	first[0].Files[0].Path = "changed"
	if second[0].Name == "changed" || second[0].Files[0].Path == "changed" {
		t.Fatal("catalog calls share mutable packs")
	}
}

func TestDevBuildWithoutKitReplaceWarns(t *testing.T) {
	t.Parallel()
	gen := func(version, kit string) []string {
		o := Options{Name: "todo", Dir: t.TempDir(), APIOnly: true, Version: version, KitReplace: kit, Answers: map[string]any{"modules": "", "module": "example.com/todo"}}
		r, err := Generate(context.Background(), o, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.Warnings
	}
	got := gen("dev", "")
	if len(got) != 1 || !strings.Contains(got[0], "SPINUP_KIT_REPLACE=") || !strings.Contains(got[0], "Try:") {
		t.Fatalf("warnings=%q", got)
	}
	if w := gen("dev", t.TempDir()); len(w) != 0 {
		t.Fatalf("replace set: %q", w)
	}
	if w := gen("0.1.0-alpha.419", ""); len(w) != 0 {
		t.Fatalf("release build: %q", w)
	}
}

func TestBunWebNextSteps(t *testing.T) {
	o := Options{Name: "todo", Dir: t.TempDir(), Answers: map[string]any{"module": "example.com/todo"}}
	result, err := Generate(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if steps := nextSteps(result, o.Name); !slices.Contains(steps, "cd web && bun install") {
		t.Fatalf("next steps = %q", steps)
	}
}

func TestExistingTargetChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(string) error
		want  string
	}{
		{"backup exists", func(dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("old"), 0600); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "README.md.orig"), []byte("old"), 0600)
		}, "README.md.orig"},
		{"file is directory", func(dir string) error { return os.Mkdir(filepath.Join(dir, "README.md"), 0755) }, "README.md"},
		{"file is symlink", func(dir string) error { return os.Symlink("missing", filepath.Join(dir, "README.md")) }, "README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "app")
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := tc.setup(dir); err != nil {
				t.Fatal(err)
			}
			o := Options{Name: "app", Dir: root, APIOnly: true, DryRun: true, Answers: map[string]any{"module": "example.com/app"}}
			result, err := Generate(t.Context(), o, nil)
			if err == nil {
				var out bytes.Buffer
				err = Apply(t.Context(), result, o, &run.Fake{}, ui.New(nil, &out, &out, ui.Options{}))
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Try:") {
				t.Fatalf("error = %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "spinup.toml")); !os.IsNotExist(err) {
				t.Fatalf("unexpected write: %v", err)
			}
		})
	}
}

func TestExistingTargetDryRun(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "app")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "README.md")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	o := Options{Name: "app", Dir: root, APIOnly: true, DryRun: true, Answers: map[string]any{"module": "example.com/app"}}
	result, err := Generate(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Apply(t.Context(), result, o, &run.Fake{}, ui.New(nil, &out, &out, ui.Options{})); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("file = %q, %v", data, err)
	}
	if _, err := os.Lstat(path + ".orig"); !os.IsNotExist(err) {
		t.Fatalf("backup exists: %v", err)
	}
}
