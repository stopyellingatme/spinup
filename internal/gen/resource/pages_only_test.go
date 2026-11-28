package resource

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	genrun "github.com/stopyellingatme/spinup/internal/gen/run"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func TestResourcePagesOnly(t *testing.T) {
	t.Parallel()
	root := embedAuthApp(t)
	config, err := os.ReadFile(filepath.Join(root, "spinup.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// Invalid API configuration must not affect page regeneration without a role flag.
	write(t, root, map[string]string{"spinup.toml": "invalid = [", "api/db/migrations/00020_create_notes.sql": "-- +goose Up\nCREATE TABLE notes (id bigint, title text);\n"})
	lock := &manifest.Lock{Packs: []string{"base", "api", "web", "auth"}}
	if _, err := run(t.Context(), gen.Input{Root: root, Lock: lock, Args: []string{"notes", "title:string"}, Flags: flagSet(t, "--pages-only")}); err != nil {
		t.Fatal(err)
	}
	// --role reads the declared roles, as a full run does.
	write(t, root, map[string]string{"spinup.toml": string(config)})
	out, err := run(t.Context(), gen.Input{Root: root, Lock: lock, Args: []string{"notes", "title:string"}, Flags: flagSet(t, "--pages-only", "--role", "manager")})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Plan.Files) != len(embedTodoPages)+1 {
		t.Fatalf("paths = %v", out.Plan.Paths())
	}
	for _, path := range out.Plan.Paths() {
		if path != navPath && !strings.HasPrefix(path, "web/src/routes/notes/") {
			t.Errorf("unexpected path %s", path)
		}
	}
	load, _ := out.Plan.Get("web/src/routes/notes/+page.ts")
	if !strings.Contains(string(load.Data), "requireRole(user, url, 'manager');") {
		t.Fatalf("role guard missing: %s", load.Data)
	}
	if len(out.Edits) != 0 {
		t.Fatalf("API edits = %v", out.Edits)
	}
	if len(out.PostSteps) != 0 {
		t.Fatalf("post-steps = %v", out.PostSteps)
	}
}

func TestResourcePagesOnlyErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		packs []string
		args  []string
		want  string
	}{
		{"no web", []string{"base", "api"}, []string{"--pages-only"}, "cannot generate pages: this app has no web app\nTry: remove --pages-only"},
		{"api only", []string{"base", "api", "web"}, []string{"--pages-only", "--api-only"}, "cannot use --pages-only with --api-only\nTry: remove one of the flags"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := freshApp(t)
			writeLock(t, root, tc.packs)
			_, err := run(t.Context(), gen.Input{Root: root, Lock: &manifest.Lock{Packs: tc.packs}, Args: []string{"note", "title:string"}, Flags: flagSet(t, tc.args...)})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestResourcePagesOnlyRefusesLikeFullRun runs the module and role checks of a full
// run with --pages-only: each flag that a full run refuses stops --pages-only with
// the same error, before any page is planned.
func TestResourcePagesOnlyRefusesLikeFullRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		modules []string
		args    []string
		edit    map[string]string
		want    string
	}{
		{"live without the live module", []string{"auth"}, []string{"--live"}, nil, "cannot generate a live feed because the live module is missing\nTry: spinup module add live"},
		{"undeclared role", []string{"auth"}, []string{"--role", "managr"}, nil, `role "managr" is not declared`},
		{"empty role list", []string{"auth"}, []string{"--role", ","}, nil, "the --role list is empty"},
		{"stale roles file", []string{"auth"}, []string{"--role", "manager"}, map[string]string{"api/internal/roles/roles.gen.go": "package roles\n"}, "differs from [auth] in spinup.toml\nTry: spinup g roles"},
		{"role without auth", nil, []string{"--role", "manager"}, nil, "the auth module is missing\nTry: spinup module add auth"},
		{"shared without auth", nil, []string{"--shared"}, nil, "cannot generate a shared resource without the auth module\nTry: drop --shared"},
		{"audit without the audit module", []string{"auth"}, []string{"--audit"}, nil, "cannot audit the resource because the audit module is missing\nTry: spinup module add audit"},
		{"audit and no-audit", []string{"auth", "audit"}, []string{"--audit", "--no-audit"}, nil, "cannot combine --audit and --no-audit\nTry: choose one audit flag"},
		{"undeclared history role", []string{"auth", "audit"}, []string{"--history-role", "auditor"}, nil, `cannot use history role "auditor" because it is not declared`},
		{"history role without audit", []string{"auth"}, []string{"--history-role", "manager"}, nil, "cannot configure audit because audit is disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := embedApp(t, tc.modules, nil)
			write(t, root, tc.edit)
			lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
			if err != nil {
				t.Fatal(err)
			}
			in := gen.Input{Root: root, Lock: lock, Args: []string{"note", "title:string"}, Flags: liveFlags(t, tc.args...)}
			_, fullErr := run(t.Context(), in)
			if fullErr == nil || !strings.Contains(fullErr.Error(), tc.want) {
				t.Fatalf("full run error = %v, want %q", fullErr, tc.want)
			}
			in.Flags = liveFlags(t, append(tc.args, "--pages-only", "--force")...)
			out, err := run(t.Context(), in)
			if err == nil || err.Error() != fullErr.Error() {
				t.Fatalf("pages-only error = %v (output %v), want the full run error %q", err, out, fullErr)
			}
		})
	}
	t.Run("mcp without the mcp module", func(t *testing.T) {
		t.Parallel()
		root := embedAuthApp(t)
		lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = run(t.Context(), gen.Input{Root: root, Lock: lock, Args: []string{"note", "title:string"}, Flags: liveFlags(t, "--mcp", "--pages-only")})
		if err == nil || !strings.Contains(err.Error(), "mcp") || !strings.Contains(err.Error(), "Try: spinup module add mcp") {
			t.Fatalf("pages-only error = %v, want the missing mcp module", err)
		}
	})
}

func TestResourcePagesOnlyNav(t *testing.T) {
	t.Parallel()
	root := embedApp(t, nil, nil)
	in := gen.Input{Root: root, Lock: &manifest.Lock{Packs: []string{"base", "api", "web"}}, Args: []string{"note", "title:string"}, Flags: flagSet(t, "--pages-only")}
	first, err := run(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vfs.Apply(root, first.Plan, vfs.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := run(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	nav, _ := second.Plan.Get(navPath)
	if got := strings.Count(string(nav.Data), "href: '/notes'"); got != 1 {
		t.Fatalf("nav entries = %d: %s", got, nav.Data)
	}
}

func TestResourcePagesOnlyVariants(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--role", "manager,staff", "--audit", "--history-role", "manager", "--live"},
		{"--shared", "--no-audit", "--live"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			root := embedApp(t, []string{"auth", "audit", "live"}, nil)
			lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
			if err != nil {
				t.Fatal(err)
			}
			in := gen.Input{Root: root, Lock: lock, Args: []string{"note", "title:string"}, Flags: liveFlags(t, args...)}
			full, err := run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := vfs.Apply(root, full.Plan, vfs.ApplyOptions{}); err != nil {
				t.Fatal(err)
			}
			in.Flags = liveFlags(t, append(args, "--pages-only", "--force")...)
			pages, err := run(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range pages.Plan.Files {
				if f.Path != navPath && !strings.HasPrefix(f.Path, "web/src/routes/notes/") {
					t.Fatalf("unexpected path %s", f.Path)
				}
				want, ok := full.Plan.Get(f.Path)
				if !ok || !bytes.Equal(f.Data, want.Data) {
					t.Errorf("%s differs from full generation", f.Path)
				}
			}
			for _, f := range full.Plan.Files {
				if strings.HasPrefix(f.Path, "web/src/routes/notes/") {
					if _, ok := pages.Plan.Get(f.Path); !ok {
						t.Errorf("pages-only omits %s", f.Path)
					}
				}
			}
		})
	}
}

func TestResourcePagesOnlyForce(t *testing.T) {
	t.Parallel()
	root := embedApp(t, nil, nil)
	g := gen.Generator{Name: "resource", Run: run}
	args := []string{"note", "title:string"}
	flags := flagSet(t, "--pages-only")
	if _, err := genrun.Run(t.Context(), g, args, flags, genrun.Options{Root: root, Force: true}); err != nil {
		t.Fatal(err)
	}
	const path = "web/src/routes/notes/+page.svelte"
	write(t, root, map[string]string{path: "<!-- edited -->"})
	if _, err := genrun.Run(t.Context(), g, args, flags, genrun.Options{Root: root}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("overwrite error = %v", err)
	}
	if _, err := genrun.Run(t.Context(), g, args, flags, genrun.Options{Root: root, Force: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || bytes.Equal(data, []byte("<!-- edited -->")) {
		t.Fatalf("forced page = %s, error = %v", data, err)
	}
}

func TestResourcePagesOnlySkipsOtherParts(t *testing.T) {
	t.Parallel()
	root := embedApp(t, nil, nil)
	ignored := Part{Name: "other", Plan: func(context.Context, Spec) (vfs.Plan, []gen.PostStep, error) {
		t.Error("pages-only called another part")
		return vfs.Plan{}, nil, nil
	}}
	out, err := build(t.Context(), gen.Input{Root: root, Args: []string{"note", "title:string"}, Flags: flagSet(t, "--pages-only")}, []Part{ignored, {Name: "pages", Plan: planPages}})
	if err != nil || out == nil {
		t.Fatalf("output = %v, error = %v", out, err)
	}
}
