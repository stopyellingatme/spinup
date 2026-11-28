package quick

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/stackversions"
)

func TestToolChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, command string
		args          []string
		output        string
		err           bool
		check         func(context.Context, *doctor.Context) doctor.Result
		want          doctor.Status
	}{
		{"go supported", "go", []string{"version"}, "go version go1.27.0 darwin/arm64", false, goVersion, doctor.OK},
		{"go newer", "go", []string{"version"}, "go version go2.0.0 linux/amd64", false, goVersion, doctor.OK},
		{"go old", "go", []string{"version"}, "go version go1.26.0 linux/amd64", false, goVersion, doctor.Fail},
		{"go malformed", "go", []string{"version"}, "go version unknown", false, goVersion, doctor.Fail},
		{"go absent", "go", []string{"version"}, "", true, goVersion, doctor.Fail},
		{"bun floor", "bun", []string{"--version"}, stackversions.MustLoad().NPM["bun"], false, bun, doctor.OK},
		{"bun old", "bun", []string{"--version"}, "1.3.9", false, bun, doctor.Fail},
		{"bun absent", "bun", []string{"--version"}, "", true, bun, doctor.Fail},
		{"docker running", "docker", []string{"info"}, "Server: Docker Engine", false, docker, doctor.OK},
		{"docker unavailable", "docker", []string{"info"}, "", true, docker, doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &exec.Fake{}
			expect := fake.Expect(tc.command, tc.args...).Return(tc.output, "", 0)
			if tc.err {
				expect.Fail(errors.New("unavailable"))
			}
			result := tc.check(context.Background(), &doctor.Context{Deps: map[string]any{"runner": fake, "web": true}})
			if result.Status != tc.want || tc.want == doctor.Fail && result.Try == "" {
				t.Fatalf("result: %+v", result)
			}
			fake.AssertDone(t)
		})
	}
}
func TestSkippedChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		check func(context.Context, *doctor.Context) doctor.Result
		deps  map[string]any
	}{
		{"bun without web", bun, nil}, {"docker no infra", docker, map[string]any{"no-infra": true}}, {"env outside project", envFile, nil}, {"ports outside project", ports, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.check(context.Background(), &doctor.Context{Deps: tc.deps}); got.Status != doctor.Skip {
				t.Fatalf("result %+v", got)
			}
		})
	}
}
func TestMissingRunner(t *testing.T) {
	t.Parallel()
	for _, check := range []func(context.Context, *doctor.Context) doctor.Result{goVersion, bun, docker, ports, envFile} {
		result := check(context.Background(), &doctor.Context{Root: t.TempDir(), Deps: map[string]any{"web": true}})
		if result.Status != doctor.Fail || !strings.Contains(result.Message, "exec.Runner") || result.Try == "" {
			t.Fatalf("result %+v", result)
		}
	}
}
func TestEnvironment(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := &doctor.Context{Root: root, Deps: map[string]any{"runner": &exec.Fake{}}}
	if got := envFile(context.Background(), c); got.Status != doctor.Fail || got.Try != "cp .env.example .env" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("PORT=8080"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := envFile(context.Background(), c); got.Status != doctor.OK {
		t.Fatal(got)
	}
}
func TestWebPackDetection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lock := manifest.New()
	lock.Packs = []string{"base", "api", "web"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	if !web(&doctor.Context{Root: root}) {
		t.Fatal("web pack not detected")
	}
	if web(&doctor.Context{Root: root, Deps: map[string]any{"web": false}}) {
		t.Fatal("no-web override ignored")
	}
}
func TestPortCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state     string
		relocate, owned bool
		want            doctor.Status
		port            int
	}{
		{name: "free", want: doctor.OK, port: 8080},
		{name: "foreign", want: doctor.Fail, port: 8080},
		{name: "relocate", relocate: true, want: doctor.Warn, port: 8080},
		{name: "owned", owned: true, want: doctor.OK, port: 8080},
		{name: "recorded", state: `{"api":{"port":18080},"web":{"port":15173}}`, owned: true, want: doctor.OK, port: 18080},
		{name: "invalid state", state: `{`, want: doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			fake := &exec.Fake{}
			if tc.state != "" {
				if err := os.Mkdir(filepath.Join(root, ".spinup"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".spinup/dev.json"), []byte(tc.state), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.port > 0 && tc.name != "free" && !tc.relocate {
				e := fake.Expect("lsof", "-nP", "-a").Return("p1234\n", "", 0)
				if tc.owned {
					fake.Expect("lsof", "-a", "-p", "1234").Return("p1234\nn"+filepath.Join(root, "api")+"\n", "", 0)
				} else {
					e.Fail(errors.New("foreign process"))
				}
			}
			listen := func(string, string) (net.Listener, error) {
				if tc.name == "free" {
					return &checkListener{}, nil
				}
				return nil, errors.New("busy")
			}
			c := &doctor.Context{Root: root, Deps: map[string]any{"runner": fake, "web": false, "relocate-ports": tc.relocate, "listen": listen}}
			result := ports(context.Background(), c)
			if result.Status != tc.want {
				t.Fatalf("result: %+v", result)
			}
			fake.AssertDone(t)
		})
	}
}

type checkListener struct{}

func (*checkListener) Accept() (net.Conn, error) { return nil, errors.New("not supported") }
func (*checkListener) Close() error              { return nil }
func (*checkListener) Addr() net.Addr            { return &net.TCPAddr{Port: 8080} }

func TestRegisteredQuickChecks(t *testing.T) {
	t.Parallel()
	found := map[string]bool{}
	for _, check := range doctor.Checks(doctor.Local, true) {
		found[check.ID] = check.Quick
	}
	want := map[string]bool{"go-version": true, "bun": true, "docker": true, "ports": true, "env-file": true, "web-server-files": true}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("quick checks = %v, want exactly %v (the old package manager and Node checks are gone)", found, want)
	}
}

func TestBunWithoutNode(t *testing.T) {
	pin := stackversions.MustLoad().NPM["bun"]
	hint := `bun upgrade or curl -fsSL https://bun.sh/install | bash -s "bun-v` + pin + `"`
	for _, tc := range []struct {
		name, output string
		absent       bool
		lockfile     bool
		want         doctor.Status
	}{
		{name: "old", output: "1.3.9", want: doctor.Fail},
		{name: "old patch", output: "1.4.1", want: doctor.Fail},
		{name: "floor", output: "1.4.2", want: doctor.OK},
		{name: "pin", output: pin, want: doctor.OK},
		{name: "newer", output: "2.0.0", want: doctor.OK},
		{name: "prerelease", output: "1.4.2-canary.1", want: doctor.Fail},
		{name: "malformed", output: "unknown", want: doctor.Fail},
		{name: "missing", absent: true, want: doctor.Fail},
		{name: "package.json only", output: pin, lockfile: true, want: doctor.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "web"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.lockfile {
				if err := os.WriteFile(filepath.Join(root, "web/bun.lock"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "web/package.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				lock := manifest.New()
				lock.Packs = []string{"web"}
				if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
					t.Fatal(err)
				}
			}
			var fake exec.Fake
			e := fake.Expect("bun", "--version").Return(tc.output+"\n", "", 0)
			if tc.absent {
				e.Fail(&exec.NotFoundError{Name: "bun"})
			}
			got := bun(t.Context(), &doctor.Context{Root: root, Deps: map[string]any{"runner": &fake}})
			if got.Status != tc.want {
				t.Fatalf("result = %+v, want %s", got, tc.want)
			}
			switch {
			case tc.absent:
				if got.Message != "bun is not available on PATH" || got.Try != "install bun and add it to PATH" {
					t.Fatalf("result = %+v", got)
				}
			case tc.want == doctor.Fail:
				if !strings.Contains(got.Message, tc.output) || !strings.Contains(got.Message, pin) || got.Try != hint {
					t.Fatalf("result = %+v", got)
				}
			default:
				if got.Message != "bun "+tc.output || got.Try != "" {
					t.Fatalf("result = %+v", got)
				}
			}
			fake.AssertDone(t)
			calls := fake.Calls()
			if len(calls) != 1 || calls[0].Name != "bun" || calls[0].Dir != filepath.Join(root, "web") {
				t.Fatalf("calls = %+v, want only bun --version in web/", calls)
			}
		})
	}
}

func TestBunMissingWebDirectory(t *testing.T) {
	t.Parallel()
	fake := &exec.Fake{}
	fake.Expect("bun", "--version").Fail(errors.New("chdir: no such file or directory"))
	result := bun(context.Background(), &doctor.Context{Root: t.TempDir(), Deps: map[string]any{"runner": fake, "web": true}})
	if result.Status != doctor.Fail || !strings.Contains(result.Message, "web/ directory is missing") {
		t.Fatalf("result: %+v", result)
	}
}
