package build

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func embedProject(t *testing.T) string {
	t.Helper()
	root := imageProject(t, "module github.com/acme/todo/api\n")
	writeBuildFile(t, root, "spinup.toml", "[app]\nname = 'todo'\n")
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeBuildFile(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestEmbedImages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		push, explicit bool
	}{
		{name: "default load"}, {name: "default push", push: true}, {name: "explicit api", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := embedProject(t)
			runner := &metadataRunner{digest: "sha256:api"}
			o := ImageOptions{Root: root, App: "todo", Push: tc.push}
			if tc.explicit {
				o.Targets = []string{"api"}
			}
			images, err := BuildImages(t.Context(), runner, o)
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || len(runner.calls) != 1 {
				t.Fatalf("images=%v calls=%v", images, runner.calls)
			}
			c := runner.calls[0]
			i := slices.Index(c.Args, "--build-context")
			if i < 0 || c.Args[i+1] != "web=web" || c.Dir != root || c.Args[len(c.Args)-1] != "api" {
				t.Fatalf("command=%#v", c)
			}
			if tc.push && images[0].Digest != "sha256:api" {
				t.Fatal(images)
			}
		})
	}
}

type embedRunner struct {
	fake   run.Fake
	before func(run.Cmd) error
}

func (r *embedRunner) Run(ctx context.Context, c run.Cmd) (run.Result, error) {
	if r.before != nil {
		if err := r.before(c); err != nil {
			return run.Result{}, err
		}
	}
	return r.fake.Run(ctx, c)
}

func TestEmbedLocal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, fail string
		dry                bool
	}{
		{name: "api"}, {name: "all", target: "all"},
		{name: "dry", dry: true},
		{name: "install failure", fail: "install"},
		{name: "web failure", fail: "web"},
		{name: "missing output", fail: "copy"},
		{name: "go failure", fail: "go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := embedProject(t)
			writeBuildFile(t, root, "api/internal/webdist/dist/old.js", "stale")
			if tc.fail != "copy" {
				writeBuildFile(t, root, "web/build/_app/immutable/start.js", "new asset")
			}
			installArgs := []string{"install", "--frozen-lockfile"}
			webArgs := []string{"--bun", "run", "build"}
			webDir := filepath.Join(root, "web")
			goArgs := []string{"build", "-tags", "embedweb", "-trimpath", "-ldflags", "-X main.version=v1", "-o", "bin/api", "./cmd/api"}
			runner := &embedRunner{}
			if !tc.dry {
				install := runner.fake.Expect("bun", installArgs...)
				if tc.fail == "install" {
					install.Fail(errors.New("install failed"))
				} else {
					web := runner.fake.Expect("bun", webArgs...)
					if tc.fail == "web" {
						web.Fail(errors.New("web failed"))
					} else if tc.fail != "copy" {
						build := runner.fake.Expect("go", goArgs...)
						if tc.fail == "go" {
							build.Fail(errors.New("go failed"))
						}
					}
				}
			}
			runner.before = func(c run.Cmd) error {
				if c.Name != "go" {
					if c.Dir != webDir {
						t.Errorf("web directory=%q, want %q", c.Dir, webDir)
					}
					if reflect.DeepEqual(c.Args, webArgs) && tc.fail == "" {
						writeBuildFile(t, root, "web/build/index.html", "fresh build")
					}
					return nil
				}
				if c.Dir != filepath.Join(root, "api") {
					t.Errorf("go directory=%q", c.Dir)
				}
				if _, err := os.Stat(filepath.Join(root, "api/internal/webdist/dist/old.js")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("old asset remains: %v", err)
				}
				data, err := os.ReadFile(filepath.Join(root, "api/internal/webdist/dist/_app/immutable/start.js"))
				if err != nil || string(data) != "new asset" {
					t.Errorf("copied asset=%q, %v", data, err)
				}
				if tc.fail == "" {
					data, err := os.ReadFile(filepath.Join(root, "api/internal/webdist/dist/index.html"))
					if err != nil || string(data) != "fresh build" {
						t.Errorf("copied index=%q, %v", data, err)
					}
				}
				return nil
			}
			var out bytes.Buffer
			err := Local(t.Context(), Options{Dir: root, Target: tc.target, Tag: "v1", DryRun: tc.dry, Out: &out, ErrOut: &out}, runner)
			if tc.fail != "" {
				if err == nil || !strings.Contains(errorText(err), "Try:") {
					t.Fatalf("error=%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			runner.fake.AssertDone(t)
			if tc.dry {
				if len(runner.fake.Calls()) != 0 {
					t.Fatal("dry run executed a command")
				}
				for _, want := range []string{"cd web && bun install --frozen-lockfile", "cd web && bun --bun run build", "web/build", "api/internal/webdist/dist", "go build -tags embedweb"} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("output lacks %q: %s", want, &out)
					}
				}
				data, err := os.ReadFile(filepath.Join(root, "api/internal/webdist/dist/old.js"))
				if err != nil || string(data) != "stale" {
					t.Fatalf("dry run changed assets: %q, %v", data, err)
				}
			}
		})
	}
}

func TestAPIOnlyBuildCommands(t *testing.T) {
	t.Parallel()
	root := embedProject(t)
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		t.Fatal(err)
	}
	lock.Packs = []string{"base", "api"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	fake := &run.Fake{}
	want := []string{"build", "-trimpath", "-ldflags", "-X main.version=dev", "-o", "bin/api", "./cmd/api"}
	fake.Expect("go", want...)
	if err := Local(t.Context(), Options{Dir: root}, fake); err != nil {
		t.Fatal(err)
	}
	fake.AssertDone(t)
	if calls := fake.Calls(); len(calls) != 1 || !reflect.DeepEqual(calls[0].Args, want) {
		t.Fatal(calls)
	}
	images := &metadataRunner{}
	if _, err := BuildImages(t.Context(), images, ImageOptions{Root: root, App: "todo"}); err != nil {
		t.Fatal(err)
	}
	if len(images.calls) != 1 || slices.Contains(images.calls[0].Args, "--build-context") {
		t.Fatal(images.calls)
	}
}

func TestInvalidBuildLock(t *testing.T) {
	t.Parallel()
	for _, image := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "image"}[image], func(t *testing.T) {
			t.Parallel()
			root := embedProject(t)
			writeBuildFile(t, root, "spinup.lock", "invalid JSON")
			fake := &run.Fake{}
			err := Local(t.Context(), Options{Dir: root, Image: image}, fake)
			if err == nil || !strings.Contains(errorText(err), "spinup.lock") || !strings.Contains(errorText(err), "Try:") {
				t.Fatalf("error=%v", err)
			}
			if len(fake.Calls()) != 0 {
				t.Fatal(fake.Calls())
			}
		})
	}
}
