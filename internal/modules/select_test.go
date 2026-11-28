package modules

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/templates"
)

type questionPrompt struct {
	calls    int
	defaults []any
}

func (p *questionPrompt) Ask(_ context.Context, _ templates.Question, value any) (any, error) {
	p.calls++
	p.defaults = append(p.defaults, value)
	return value, nil
}

func TestSelectMonitoringProfile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, configured, locked, flag, want string
		interactive                          bool
	}{
		{name: "existing full", configured: "full", want: "full"},
		{name: "existing none", configured: "none", want: "none"},
		{name: "prompt default", configured: "full", want: "full", interactive: true},
		{name: "explicit flag", configured: "full", flag: "lite", want: "lite"},
		{name: "missing profile", want: "lite"},
		{name: "invalid profile", configured: "bad", want: "lite"},
		{name: "stale locked answer", configured: "full", locked: "lite", want: "full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &project.Config{}
			cfg.Monitoring.Profile = tc.configured
			lock := manifest.New()
			lock.Packs = []string{"base", "api", "ci", "deploy"}
			lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "modules": []string{"ci", "deploy"}, "db_version": "18"}
			if tc.locked != "" {
				lock.Answers["monitoring_profile"] = tc.locked
			}
			flags := map[string]any{}
			if tc.flag != "" {
				flags["monitoring_profile"] = tc.flag
			}
			prompt := &questionPrompt{}
			got, err := Select(t.Context(), SelectOptions{Config: cfg, Lock: lock, FS: templates.Embedded(), Names: []string{"monitoring"}, Answers: flags, Interactive: tc.interactive, Prompter: prompt})
			if err != nil {
				t.Fatal(err)
			}
			if got.Answers["monitoring_profile"] != tc.want {
				t.Fatalf("answers=%v", got.Answers)
			}
			if tc.interactive && (len(prompt.defaults) != 1 || prompt.defaults[0] != tc.want) {
				t.Fatalf("prompt defaults=%v", prompt.defaults)
			}
		})
	}
}

func TestSelect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		modules                 []string
		names                   []string
		flags                   map[string]any
		web, interactive        bool
		wantAdded, wantRequired []string
		wantPacks               []string
		wantError               string
	}{
		{name: "dependency closure", names: []string{"monitoring"}, wantAdded: []string{"deploy", "monitoring"}, wantRequired: []string{"deploy"}},
		{name: "existing dependency", modules: []string{"deploy"}, names: []string{"monitoring"}, flags: map[string]any{"monitoring_profile": "full"}, wantAdded: []string{"monitoring"}},
		{name: "duplicate request", names: []string{"jobs", "jobs"}, wantAdded: []string{"jobs"}},
		{name: "already enabled", modules: []string{"jobs"}, names: []string{"jobs"}},
		{name: "unknown", names: []string{"bogus"}, wantError: "Try: spinup module list"},
		{name: "core", names: []string{"web"}, wantError: "unknown module"},
		{name: "web required", names: []string{"auth"}, wantError: "API-only"},
		{name: "auth allowed", names: []string{"auth"}, web: true, wantAdded: []string{"auth"}, wantPacks: []string{"base", "api", "web", "auth"}},
		{name: "flags adds auth", names: []string{"flags"}, web: true, wantAdded: []string{"auth", "flags"}, wantRequired: []string{"auth"}, wantPacks: []string{"base", "api", "web", "auth", "flags"}},
		{name: "live adds auth", names: []string{"live"}, web: true, wantAdded: []string{"auth", "live"}, wantRequired: []string{"auth"}, wantPacks: []string{"base", "api", "web", "auth", "live"}},
		{name: "flags and live with auth", modules: []string{"auth"}, names: []string{"live", "flags"}, web: true, wantAdded: []string{"flags", "live"}, wantPacks: []string{"base", "api", "web", "auth", "flags", "live"}},
		{name: "apikeys allowed", names: []string{"apikeys"}, web: true, wantAdded: []string{"apikeys", "auth"}, wantRequired: []string{"auth"}},
		{name: "billing allowed", names: []string{"billing"}, web: true, wantAdded: []string{"auth", "billing", "jobs"}, wantRequired: []string{"auth", "jobs"}},
		{name: "audit allowed", names: []string{"audit"}, web: true, wantAdded: []string{"audit", "auth"}, wantRequired: []string{"auth"}},
		{name: "mcp adds apikeys", names: []string{"mcp"}, web: true, wantAdded: []string{"apikeys", "auth", "mcp"}, wantRequired: []string{"apikeys", "auth"}},
		{name: "multiple requests", modules: []string{"auth"}, names: []string{"jobs", "mcp"}, web: true, wantAdded: []string{"apikeys", "jobs", "mcp"}, wantRequired: []string{"apikeys"}},
		{name: "locked audit", modules: []string{"auth", "audit"}, names: []string{"jobs"}, web: true, wantAdded: []string{"jobs"}},
		{name: "jobs allowed", names: []string{"jobs"}, web: true, wantAdded: []string{"jobs"}},
		{name: "web available", names: []string{"auth"}, web: true, wantAdded: []string{"auth"}},
		{name: "invalid profile", names: []string{"monitoring"}, flags: map[string]any{"monitoring_profile": "wrong"}, wantError: "--monitoring-profile"},
		{name: "unselected flag", names: []string{"jobs"}, flags: map[string]any{"monitoring_profile": "full"}, wantError: "does not belong"},
		{name: "interactive default", names: []string{"monitoring"}, interactive: true, wantAdded: []string{"deploy", "monitoring"}, wantRequired: []string{"deploy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &project.Config{Modules: slices.Clone(tc.modules)}
			lock := manifest.New()
			lock.Packs = append([]string{"base", "api"}, tc.modules...)
			if tc.web {
				lock.Packs = append(lock.Packs, "web")
			}
			lock.Answers = map[string]any{"app_name": "demo", "module": "example.com/demo", "modules": slices.Clone(tc.modules), "db_version": "18"}
			original := slices.Clone(lock.Packs)
			prompt := &questionPrompt{}
			got, err := Select(context.Background(), SelectOptions{Config: cfg, Lock: lock, FS: templates.Embedded(), Names: tc.names, Answers: tc.flags, Interactive: tc.interactive, Prompter: prompt})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Added, tc.wantAdded) || !slices.Equal(got.Required, tc.wantRequired) {
				t.Fatalf("selection=%+v", got)
			}
			if tc.wantPacks != nil {
				if !slices.Equal(got.Packs, tc.wantPacks) {
					t.Fatalf("packs=%v, want %v", got.Packs, tc.wantPacks)
				}
				enabled := slices.DeleteFunc(slices.Clone(tc.wantPacks), core)
				slices.Sort(enabled)
				if !reflect.DeepEqual(got.Answers["modules"], enabled) {
					t.Fatalf("answers=%v", got.Answers)
				}
			}
			if !slices.Equal(original, lock.Packs) || !reflect.DeepEqual(cfg.Modules, tc.modules) {
				t.Fatal("mutated input")
			}
			if !tc.interactive && prompt.calls != 0 {
				t.Fatal("prompted without a terminal")
			}
			if slices.Contains(tc.names, "monitoring") {
				want := "lite"
				if tc.flags != nil {
					want = tc.flags["monitoring_profile"].(string)
				}
				if got.Answers["monitoring_profile"] != want {
					t.Fatalf("answers=%v", got.Answers)
				}
				if tc.interactive && prompt.calls != 1 {
					t.Fatalf("prompts=%d", prompt.calls)
				}
			}
		})
	}
}

func TestSelectLockedQuestions(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"base/pack.toml": {Data: []byte("name='base'\n")},
		"api/pack.toml":  {Data: []byte("name='api'\n")},
		"jobs/pack.toml": {Data: []byte("name='jobs'\nrequires=['api']\n[[questions]]\nkey='queue_name'\nprompt='Queue name'\ntype='string'\n")},
	}
	lock := manifest.New()
	lock.Packs = []string{"base", "api"}
	for _, flags := range []map[string]any{nil, {"queue_name": "priority"}} {
		got, err := Select(context.Background(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: fsys, Names: []string{"jobs"}, Answers: flags})
		if flags == nil {
			if err == nil || !strings.Contains(err.Error(), "--queue-name") {
				t.Fatalf("error=%v", err)
			}
		} else if err != nil || got.Answers["queue_name"] != "priority" {
			t.Fatalf("selection=%v error=%v", got, err)
		}
	}
}

// TestSelectOldArchive rejects new modules whose locked packs lack browser pages.
func TestSelectOldArchive(t *testing.T) {
	t.Parallel()
	old := fstest.MapFS{
		"base/pack.toml":           {Data: []byte("name='base'\n")},
		"api/pack.toml":            {Data: []byte("name='api'\n")},
		"web/pack.toml":            {Data: []byte("name='web'\nrequires=['api']\n")},
		"auth/pack.toml":           {Data: []byte("name='auth'\nrequires=['web']\n[[files]]\npath='web/src/routes/login/+page.server.ts'\nsource='files/login.ts'\nclass='scaffold'\n")},
		"auth/files/login.ts":      {Data: []byte("export {};\n")},
		"flags/pack.toml":          {Data: []byte("name='flags'\nrequires=['auth']\n")},
		"apikeys/pack.toml":        {Data: []byte("name='apikeys'\nrequires=['auth']\n[[files]]\npath='web/src/routes/settings/api-keys/+page.server.ts'\nsource='files/keys.ts'\nclass='scaffold'\n")},
		"apikeys/files/keys.ts":    {Data: []byte("export {};\n")},
		"billing/pack.toml":        {Data: []byte("name='billing'\nrequires=['auth','jobs']\n[[files]]\npath='web/src/routes/settings/billing/+page.server.ts'\nsource='files/billing.ts'\nclass='scaffold'\n")},
		"billing/files/billing.ts": {Data: []byte("export {};\n")},
		"jobs/pack.toml":           {Data: []byte("name='jobs'\nrequires=['api']\n")},
		"mcp/pack.toml":            {Data: []byte("name='mcp'\nrequires=['auth','apikeys']\n")},
		"audit/pack.toml":          {Data: []byte("name='audit'\nrequires=['auth']\n")},
	}
	current := fstest.MapFS{}
	for name, file := range old {
		current[name] = file
	}
	current["auth/pack.toml"] = &fstest.MapFile{Data: []byte("name='auth'\nrequires=['web']\n[[files]]\npath='web/src/routes/login/+page.ts'\nsource='embed/routes/login/+page.ts'\nclass='scaffold'\n")}
	current["auth/embed/routes/login/+page.ts"] = &fstest.MapFile{Data: []byte("export {};\n")}
	current["apikeys/pack.toml"] = &fstest.MapFile{Data: []byte("name='apikeys'\nrequires=['auth']\n[[files]]\npath='web/src/routes/settings/api-keys/+page.ts'\nsource='embed/routes/settings/api-keys/+page.ts'\nclass='scaffold'\n")}
	current["apikeys/embed/routes/settings/api-keys/+page.ts"] = &fstest.MapFile{Data: []byte("export {};\n")}
	current["billing/pack.toml"] = &fstest.MapFile{Data: []byte("name='billing'\nrequires=['auth','jobs']\n[[files]]\npath='web/src/routes/settings/billing/+page.ts'\nsource='embed/routes/settings/billing/+page.ts'\nclass='scaffold'\n")}
	current["billing/embed/routes/settings/billing/+page.ts"] = &fstest.MapFile{Data: []byte("export {};\n")}
	for _, tc := range []struct {
		name      string
		fsys      fstest.MapFS
		names     []string
		locked    []string
		errModule string
	}{
		{name: "old auth", fsys: old, names: []string{"auth"}, errModule: "auth"},
		{name: "old auth through flags", fsys: old, names: []string{"flags"}, errModule: "auth"},
		{name: "old apikeys", fsys: old, names: []string{"apikeys"}, locked: []string{"auth"}, errModule: "apikeys"},
		{name: "old billing", fsys: old, names: []string{"billing"}, locked: []string{"auth"}, errModule: "billing"},
		{name: "old apikeys through mcp", fsys: old, names: []string{"mcp"}, locked: []string{"auth"}, errModule: "apikeys"},
		{name: "current auth", fsys: current, names: []string{"auth"}},
		{name: "current flags", fsys: current, names: []string{"flags"}},
		{name: "current apikeys", fsys: current, names: []string{"apikeys"}},
		{name: "current billing", fsys: current, names: []string{"billing"}},
		{name: "current mcp", fsys: current, names: []string{"mcp"}},
		{name: "locked auth", fsys: old, names: []string{"flags"}, locked: []string{"auth"}},
		{name: "locked apikeys", fsys: old, names: []string{"mcp"}, locked: []string{"auth", "apikeys"}},
		{name: "locked billing", fsys: old, names: []string{"billing"}, locked: []string{"auth", "billing", "jobs"}},
		{name: "audit needs no marker", fsys: old, names: []string{"audit"}, locked: []string{"auth"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lock := manifest.New()
			lock.Packs = append([]string{"base", "api", "web"}, tc.locked...)
			got, err := Select(context.Background(), SelectOptions{Config: &project.Config{}, Lock: lock, FS: tc.fsys, Names: tc.names})
			if tc.errModule != "" {
				want := "cannot add " + tc.errModule + " to this app: the locked templates lack the browser " + tc.errModule + " pages\nTry: run spinup upgrade, then repeat the module addition"
				if err == nil || err.Error() != want {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("selection=%+v error=%v", got, err)
			}
			for _, name := range tc.names {
				if !slices.Contains(got.Packs, name) {
					t.Errorf("selection lacks %s: %+v", name, got)
				}
			}
		})
	}
}
