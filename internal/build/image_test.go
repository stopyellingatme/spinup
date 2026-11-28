package build

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/ui"
)

func TestBuildImages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		push     bool
		registry string
		wantRef  string
		wantArgs []string
	}{
		{
			name:     "push",
			push:     true,
			wantRef:  "ghcr.io/acme/todo-api:v1",
			wantArgs: []string{"buildx", "build", "--platform", "linux/amd64", "-f", "deploy/Dockerfile.api", "-t", "ghcr.io/acme/todo-api:v1", "--build-arg", "VERSION=v1", "--provenance=mode=max", "--sbom=true"},
		},
		{
			name:     "registry override",
			push:     true,
			registry: "registry.example",
			wantRef:  "registry.example/acme/todo-api:v1",
			wantArgs: []string{"buildx", "build", "--platform", "linux/amd64", "-f", "deploy/Dockerfile.api", "-t", "registry.example/acme/todo-api:v1", "--build-arg", "VERSION=v1", "--provenance=mode=max", "--sbom=true"},
		},
		{
			name:     "load",
			wantRef:  "todo-api:v1",
			wantArgs: []string{"buildx", "build", "--platform", "linux/amd64", "-f", "deploy/Dockerfile.api", "-t", "todo-api:v1", "--build-arg", "VERSION=v1", "--load", "api"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := imageProject(t, "module github.com/acme/todo/api\n")
			runner := &metadataRunner{digest: "sha256:api"}
			images, err := BuildImages(context.Background(), runner, ImageOptions{Root: root, App: "todo", Tag: "v1", Push: tc.push, Registry: tc.registry, PublicOrigin: "https://todo.example"})
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || images[0].Ref != tc.wantRef || images[0].Digest != map[bool]string{true: "sha256:api", false: ""}[tc.push] {
				t.Fatalf("images = %#v", images)
			}
			calls := runner.calls
			if len(calls) != 1 {
				t.Fatalf("calls = %#v", calls)
			}
			if !reflect.DeepEqual(calls[0].Args[:len(tc.wantArgs)], tc.wantArgs) {
				t.Fatalf("api args = %#v", calls[0].Args)
			}
			if tc.push {
				if calls[0].Args[len(calls[0].Args)-2] != "--push" || calls[0].Args[len(calls[0].Args)-1] != "api" {
					t.Fatalf("api args = %#v", calls[0].Args)
				}
			} else if !reflect.DeepEqual(calls[0].Args, tc.wantArgs) {
				t.Fatalf("api args = %#v", calls[0].Args)
			}
		})
	}
}

func imageProject(t *testing.T, mod string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "api"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "api", "go.mod"), []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestBuildImagesHasNoWebImage(t *testing.T) {
	t.Parallel()
	root := imageProject(t, "module github.com/acme/todo/api\n")
	writeBuildFile(t, root, "deploy/Dockerfile.web", "FROM scratch\n")
	images := &metadataRunner{}
	got, err := BuildImages(t.Context(), images, ImageOptions{Root: root, App: "todo", Tag: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "api" || len(images.calls) != 1 {
		t.Fatalf("a leftover deploy/Dockerfile.web builds no web image: %+v, %d calls", got, len(images.calls))
	}
	_, err = BuildImages(t.Context(), images, ImageOptions{Root: root, App: "todo", Targets: []string{"web"}})
	var userErr *ui.Error
	if !errors.As(err, &userErr) || !strings.Contains(userErr.Why, "unknown image target web") || userErr.Try != "pass one of: api" {
		t.Fatalf("target web: %v", err)
	}
}

func TestBuildImagesService(t *testing.T) {
	t.Parallel()
	service := services.Service{Name: "ocr"}
	for _, tc := range []struct {
		name string
		push bool
		want []string
		ref  string
	}{
		{
			name: "load",
			want: []string{"buildx", "build", "--platform", "linux/amd64", "-f", "services/ocr/Dockerfile", "-t", "todo-ocr:v1", "--build-arg", "VERSION=v1", "--load", "services/ocr"},
			ref:  "todo-ocr:v1",
		},
		{
			name: "push",
			push: true,
			want: []string{"buildx", "build", "--platform", "linux/amd64", "-f", "services/ocr/Dockerfile", "-t", "ghcr.io/acme/todo-ocr:v1", "--build-arg", "VERSION=v1", "--provenance=mode=max", "--sbom=true"},
			ref:  "ghcr.io/acme/todo-ocr:v1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := imageProject(t, "module github.com/acme/todo/api\n")
			runner := &metadataRunner{digest: "sha256:ocr"}
			images, err := BuildImages(t.Context(), runner, ImageOptions{Root: root, App: "todo", Tag: "v1", Push: tc.push, Targets: []string{"ocr"}, Services: []services.Service{service}})
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || images[0].Name != "ocr" || images[0].Ref != tc.ref {
				t.Fatalf("images = %#v", images)
			}
			if !reflect.DeepEqual(runner.calls[0].Args[:len(tc.want)], tc.want) {
				t.Fatalf("args = %#v", runner.calls[0].Args)
			}
			if tc.push && runner.calls[0].Args[len(runner.calls[0].Args)-1] != "services/ocr" {
				t.Fatalf("args = %#v", runner.calls[0].Args)
			}
		})
	}
}

func TestBuildImagesUnknownTarget(t *testing.T) {
	t.Parallel()
	root := imageProject(t, "module github.com/acme/todo/api\n")
	_, err := BuildImages(t.Context(), &metadataRunner{}, ImageOptions{Root: root, App: "todo", Targets: []string{"missing"}, Services: []services.Service{{Name: "ocr"}}})
	var userErr *ui.Error
	if !errors.As(err, &userErr) || userErr.Try != "pass one of: api, ocr" {
		t.Fatalf("error = %v", err)
	}
}

type metadataRunner struct {
	digest string
	calls  []run.Cmd
}

func (r *metadataRunner) Run(_ context.Context, c run.Cmd) (run.Result, error) {
	r.calls = append(r.calls, c)
	for index, arg := range c.Args {
		if arg == "--metadata-file" && r.digest != "" {
			data, err := json.Marshal(map[string]string{"containerimage.digest": r.digest})
			if err != nil {
				return run.Result{}, err
			}
			if err := os.WriteFile(c.Args[index+1], data, 0600); err != nil {
				return run.Result{}, err
			}
		}
	}
	return run.Result{}, nil
}
