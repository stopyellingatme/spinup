package quick

import (
	"context"
	"errors"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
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
		{"node supported", "node", []string{"--version"}, "v24.0.0", false, nodeVersion, doctor.OK},
		{"node old", "node", []string{"--version"}, "v22.17.0", false, nodeVersion, doctor.Fail},
		{"node absent", "node", []string{"--version"}, "", true, nodeVersion, doctor.Fail},
		{"pnpm supported", "pnpm", []string{"--version"}, "12.11.2", false, pnpm, doctor.OK},
		{"pnpm absent", "pnpm", []string{"--version"}, "", true, pnpm, doctor.Fail},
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
		{"node without web", nodeVersion, nil}, {"pnpm without web", pnpm, nil}, {"docker no infra", docker, map[string]any{"no-infra": true}}, {"env outside project", envFile, nil}, {"ports outside project", ports, nil},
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
	for _, check := range []func(context.Context, *doctor.Context) doctor.Result{goVersion, nodeVersion, pnpm, docker, ports, envFile} {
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
	for _, name := range []string{"go-version", "node-version", "pnpm", "docker", "ports", "env-file"} {
		if !found[name] {
			t.Errorf("missing quick check: %s", name)
		}
	}
}

func TestNodeVersionWithoutNode(t *testing.T) {
	for _, tc := range []struct {
		name, manager string
		lockfile      bool
	}{
		{name: "bun answer", manager: "bun"},
		{name: "bun lockfile", lockfile: true},
		{name: "pnpm answer with bun lockfile", manager: "pnpm", lockfile: true},
		{name: "pnpm needs Node", manager: "pnpm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			if _, err := osexec.LookPath("node"); !errors.Is(err, osexec.ErrNotFound) {
				t.Fatalf("node lookup = %v, want not found", err)
			}
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "web"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.manager != "" {
				lock := manifest.New()
				lock.Packs = []string{"web"}
				lock.Answers["package_manager"] = tc.manager
				if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lockfile {
				if err := os.WriteFile(filepath.Join(root, "web/bun.lock"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "web/package.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var fake exec.Fake
			bun := tc.manager == "bun" || tc.lockfile
			if !bun {
				fake.Expect("node", "--version").Fail(&exec.NotFoundError{Name: "node"})
			}
			got := nodeVersion(t.Context(), &doctor.Context{Root: root, Deps: map[string]any{"runner": &fake}})
			if bun {
				if got.Status != doctor.Skip || got.Message != "bun app: Node is not needed" || len(fake.Calls()) != 0 {
					t.Fatalf("result = %+v, calls = %+v", got, fake.Calls())
				}
			} else if got.Status != doctor.Fail || got.Try == "" {
				t.Fatalf("result = %+v", got)
			}
			fake.AssertDone(t)
		})
	}
}

func TestBunPackageManagerWithoutNode(t *testing.T) {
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
		{name: "lockfile only", output: pin, lockfile: true, want: doctor.OK},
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
				lock.Answers["package_manager"] = "bun"
				if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
					t.Fatal(err)
				}
			}
			var fake exec.Fake
			e := fake.Expect("bun", "--version").Return(tc.output+"\n", "", 0)
			if tc.absent {
				e.Fail(&exec.NotFoundError{Name: "bun"})
			}
			got := pnpm(t.Context(), &doctor.Context{Root: root, Deps: map[string]any{"runner": &fake}})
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

func TestPnpmPin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, manifest, answer string
		want                   doctor.Status
		hint                   string
	}{
		{"match", `{"packageManager":"pnpm@12.11.2"}`, "12.11.2", doctor.OK, ""},
		{"match with hash", `{"packageManager":"pnpm@12.11.2+sha512.abc"}`, "12.11.2", doctor.OK, ""},
		{"stale global", `{"packageManager":"pnpm@12.11.2"}`, "7.28.0", doctor.Fail, "corepack enable pnpm"},
		{"same major, other patch", `{"packageManager":"pnpm@12.11.2"}`, "12.9.0", doctor.Fail, "corepack enable pnpm"},
		{"no pin", `{"name":"web"}`, "7.28.0", doctor.OK, ""},
		{"unparseable manifest", `{`, "7.28.0", doctor.OK, ""},
		{"other tool pinned", `{"packageManager":"yarn@4.0.0"}`, "7.28.0", doctor.OK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "web", "package.json"), []byte(tc.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			fake := &exec.Fake{}
			fake.Expect("pnpm", "--version").Return(tc.answer, "", 0)
			result := pnpm(context.Background(), &doctor.Context{Root: root, Deps: map[string]any{"runner": fake, "web": true}})
			if result.Status != tc.want || !strings.Contains(result.Try, tc.hint) {
				t.Fatalf("result: %+v", result)
			}
			if call := fake.Calls()[0]; call.Dir != filepath.Join(root, "web") {
				t.Fatalf("pnpm ran in %q, want web/", call.Dir)
			}
		})
	}
}

func TestBunSkipsPin(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web", "package.json"), []byte(`{"packageManager":"pnpm@12.11.2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := manifest.New()
	lock.Answers = map[string]any{"package_manager": "bun"}
	lock.Packs = []string{"web"}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	fake := &exec.Fake{}
	fake.Expect("bun", "--version").Return(stackversions.MustLoad().NPM["bun"], "", 0)
	if result := pnpm(context.Background(), &doctor.Context{Root: root, Deps: map[string]any{"runner": fake}}); result.Status != doctor.OK {
		t.Fatalf("result: %+v", result)
	}
}

func TestPnpmMissingWebDirectory(t *testing.T) {
	t.Parallel()
	fake := &exec.Fake{}
	fake.Expect("pnpm", "--version").Fail(errors.New("chdir: no such file or directory"))
	result := pnpm(context.Background(), &doctor.Context{Root: t.TempDir(), Deps: map[string]any{"runner": fake, "web": true}})
	if result.Status != doctor.Fail || !strings.Contains(result.Message, "web/ directory is missing") {
		t.Fatalf("result: %+v", result)
	}
}
