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
	// Invalid API configuration must not affect page regeneration.
	write(t, root, map[string]string{"spinup.toml": "invalid = [", "api/db/migrations/00020_create_notes.sql": "-- +goose Up\nCREATE TABLE notes (id bigint, title text);\n"})
	lock := &manifest.Lock{Packs: []string{"base", "api", "web", "auth"}}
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
