package devloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/stackversions"
)

type stackFake struct {
	mu                      sync.Mutex
	commands                []exec.Cmd
	events                  []string
	cancel                  context.CancelFunc
	stopAt                  int
	failMigrate, failDoctor bool
	children                []*stackChild
}

func (f *stackFake) Run(ctx context.Context, c exec.Cmd) (exec.Result, error) {
	if ctx.Err() != nil {
		return exec.Result{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, c)
	args := strings.Join(c.Args, " ")
	f.events = append(f.events, c.Name+" "+args)
	if f.failDoctor && c.Name == "docker" && args == "info" {
		return exec.Result{}, errors.New("Docker stopped")
	}
	if f.failMigrate && args == "run ./cmd/api migrate up" {
		return exec.Result{}, errors.New("bad migration")
	}
	output := ""
	switch c.Name {
	case "go":
		if args == "version" {
			output = "go version go1.27.2 darwin/arm64"
		}
	case "bun":
		output = "1.4.2"
	case "git":
		output = "git version 2.50.0"
	}
	return exec.Result{Stdout: []byte(output)}, nil
}
func (f *stackFake) Start(_ context.Context, c exec.Cmd) (Child, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, c)
	f.events = append(f.events, "start "+c.Name+" "+strings.Join(c.Args, " "))
	child := &stackChild{done: make(chan struct{})}
	f.children = append(f.children, child)
	if len(f.children) == f.stopAt {
		f.cancel()
	}
	return child, nil
}

type stackChild struct {
	once       sync.Once
	done       chan struct{}
	terminated bool
}

func (c *stackChild) Wait() error { <-c.done; return nil }
func (c *stackChild) Terminate() error {
	c.terminated = true
	c.once.Do(func() { close(c.done) })
	return nil
}
func (c *stackChild) Kill() error { c.once.Do(func() { close(c.done) }); return nil }
func devProject(t *testing.T, web bool) string {
	t.Helper()
	root := t.TempDir()
	writeInput(t, root, "spinup.toml", "behavior_version = 3\n[app]\nname = \"todo\"\nmodule = \"example.com/todo\"\n")
	writeInput(t, root, ".env", "PORT=8080\n")
	lock := manifest.New()
	lock.Packs = []string{"base", "api"}
	if web {
		lock.Packs = append(lock.Packs, "web")
	}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	return root
}
func (c *stackChild) Alive() bool { return false }

func TestRunOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                 string
		web, noWeb, noInfra, down, lgtm, wgo bool
		fail                                 string
	}{
		{name: "full", web: true, down: true, lgtm: true},
		{name: "api only"},
		{name: "no web", web: true, noWeb: true},
		{name: "no infra", web: true, noInfra: true},
		{name: "wgo", wgo: true},
		{name: "migration failure", down: true, fail: "migration"},
		{name: "doctor failure", fail: "doctor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := devProject(t, tc.web)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			children := 1
			if tc.web && !tc.noWeb {
				children = 2
			}
			fake := &stackFake{cancel: cancel, stopAt: children, failMigrate: tc.fail == "migration", failDoctor: tc.fail == "doctor"}
			var out bytes.Buffer
			options := Options{Dir: root, NoWeb: tc.noWeb, NoInfra: tc.noInfra, Down: tc.down, LGTM: tc.lgtm, Out: &out, Starter: fake, NoColor: true, PortAllocator: func(port int) (int, error) { return port, nil }}
			if tc.wgo {
				options.Watch = "wgo"
				writeInput(t, root, "api/tools.mod", "module example.com/todo/api\ngo 1.26.0\ntool (\n github.com/bokwoon95/wgo\n)\n")
			}
			err := Run(ctx, options, fake)
			if (err != nil) != (tc.fail != "") {
				t.Fatalf("Run error: %v\n%s", err, &out)
			}
			if tc.fail == "doctor" {
				if len(fake.commands) != 1 || !strings.Contains(err.Error(), "Try: start Docker") {
					t.Fatalf("commands: %v err=%v", fake.events, err)
				}
				return
			}
			for _, c := range fake.commands {
				if c.Name == "go" && len(c.Env) > 0 && !slices.Contains(c.Env, "SPINUP_BEHAVIOR_VERSION=3") {
					t.Errorf("go command %v misses SPINUP_BEHAVIOR_VERSION=3 in %v", c.Args, c.Env)
				}
			}
			migrate, up, api, web, down := -1, -1, -1, -1, -1
			for index, event := range fake.events {
				switch {
				case strings.Contains(event, "migrate up"):
					migrate = index
				case strings.HasSuffix(event, "up -d --wait"):
					up = index
				case strings.HasPrefix(event, "start go"):
					api = index
				case strings.HasPrefix(event, "start bun"):
					web = index
				case strings.HasSuffix(event, " down"):
					down = index
				}
			}
			if migrate < 0 || !tc.noInfra && (up < 0 || migrate < up) {
				t.Fatalf("startup order: %v", fake.events)
			}
			if tc.down && (down < migrate || down < api || down < web) {
				t.Fatalf("down order: %v", fake.events)
			}
			if !tc.down && down >= 0 || tc.noInfra && up >= 0 {
				t.Fatalf("unexpected infrastructure call: %v", fake.events)
			}
			if tc.fail == "migration" {
				if api >= 0 || web >= 0 {
					t.Fatal("started processes after migration failed")
				}
				return
			}
			if api < migrate || children == 2 && web < api || children == 1 && web >= 0 {
				t.Fatalf("process order: %v", fake.events)
			}
			for _, child := range fake.children {
				if !child.terminated {
					t.Fatal("child did not receive TERM")
				}
			}
			var ports Ports
			data, err := os.ReadFile(filepath.Join(root, ".spinup/dev.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &ports); err != nil {
				t.Fatal(err)
			}
			if ports.API.Port != 8080 || children == 2 && ports.Web.Port != 5173 {
				t.Fatalf("state: %s", data)
			}
			for _, command := range fake.commands {
				if tc.noInfra && command.Name == "docker" {
					t.Fatal("--no-infra ran Docker")
				}
				if (!tc.web || tc.noWeb) && (command.Name == "bun" || command.Name == "bunx") {
					t.Fatal("web tool ran without web")
				}
				if command.Name == "go" && slices.Contains(command.Args, "tool") {
					if command.Dir != filepath.Join(root, "api") || !slices.Contains(command.Env, "PORT=8080") {
						t.Fatalf("api command: %+v", command)
					}
					if tc.wgo && !slices.Contains(command.Args, "wgo") {
						t.Fatal("wgo not selected")
					}
				}
				if command.Name == "bun" && slices.Contains(command.Args, "dev") {
					if !reflect.DeepEqual(command.Env, []string{"API_URL=http://localhost:8080", "PUBLIC_ORIGIN=http://localhost:5173"}) || !reflect.DeepEqual(command.Args, []string{"--bun", "run", "dev", "--port", "5173", "--strictPort"}) || command.Dir != filepath.Join(root, "web") {
						t.Fatalf("web command: %+v", command)
					}
				}
			}
			if tc.lgtm {
				data, err := os.ReadFile(filepath.Join(root, ".spinup/compose.lgtm.yml"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), stackversions.MustLoad().Images["otel-lgtm"].Ref()) {
					t.Fatalf("LGTM override: %s", data)
				}
			}
		})
	}
}

func TestValidationAndWGOGuard(t *testing.T) {
	t.Parallel()
	if err := validate(Options{}, "windows"); err == nil || !strings.Contains(err.Error(), "WSL2") {
		t.Fatalf("Windows: %v", err)
	}
	for _, o := range []Options{{Watch: "bad"}, {Port: -1}, {APIPort: 65536}} {
		if err := validate(o, "linux"); err == nil || !strings.Contains(err.Error(), "Try:") {
			t.Fatalf("invalid options: %+v, %v", o, err)
		}
	}
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"absent", "", false}, {"require only", "require github.com/bokwoon95/wgo v0.6.0", false}, {"comment", "// tool github.com/bokwoon95/wgo", false}, {"single", "tool github.com/bokwoon95/wgo", true}, {"block", "tool (\n github.com/bokwoon95/wgo\n)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeInput(t, root, "api/tools.mod", tc.text)
			if err := requireWGO(root); (err == nil) != tc.want {
				t.Fatalf("wgo: %v", err)
			}
		})
	}
}

func TestBunDev(t *testing.T) {
	t.Parallel()
	root := devProject(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake := &stackFake{cancel: cancel, stopAt: 2}
	if err := Run(ctx, Options{Dir: root, NoInfra: true, Starter: fake, PortAllocator: func(port int) (int, error) { return port, nil }}, fake); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range fake.commands {
		if c.Name != "bun" && c.Name != "go" && c.Name != "lsof" {
			t.Fatalf("dev ran %s, want only bun and go: %+v", c.Name, c)
		}
		if c.Name == "bun" && slices.Contains(c.Args, "dev") {
			found = true
			if c.Dir != filepath.Join(root, "web") || !reflect.DeepEqual(c.Args, []string{"--bun", "run", "dev", "--port", "5173", "--strictPort"}) {
				t.Fatalf("dev command = %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("bun dev did not start")
	}
}

func TestRunInstallsMissingWebDependencies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		web         bool
		noWeb       bool
		nodeModules bool
		want        exec.Cmd
	}{
		{name: "bun", web: true, want: exec.Cmd{Name: "bun", Args: []string{"install", "--frozen-lockfile"}}},
		{name: "present dependencies", web: true, nodeModules: true},
		{name: "no web", web: true, noWeb: true},
		{name: "API only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := devProject(t, tc.web)
			if tc.nodeModules {
				if err := os.MkdirAll(filepath.Join(root, "web", "node_modules"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fake := &stackFake{cancel: cancel, stopAt: 1}
			if err := Run(ctx, Options{Dir: root, NoWeb: tc.noWeb, NoInfra: true, Starter: fake, PortAllocator: func(port int) (int, error) { return port, nil }}, fake); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, command := range fake.commands {
				if command.Name == tc.want.Name && reflect.DeepEqual(command.Args, tc.want.Args) {
					found = true
					if tc.want.Name == "bun" && command.Dir != filepath.Join(root, "web") {
						t.Fatalf("bun install directory = %q, want web", command.Dir)
					}
				}
			}
			if found != (tc.want.Name != "") {
				t.Fatalf("install found=%v, want=%v: %#v", found, tc.want.Name != "", fake.commands)
			}
		})
	}
}

// fakesRun runs the dev loop for an app with the jobs module. With fakes the app has
// api/cmd/fakes/main.go. busy makes the allocator refuse the port 8089.
func fakesRun(t *testing.T, fakes, busy bool) (string, *stackFake, string) {
	t.Helper()
	root := serviceProject(t, false, true)
	writeInput(t, root, "api/cmd/api/main.go", "package main\n")
	if fakes {
		writeInput(t, root, "api/cmd/fakes/main.go", "package main\n")
	}
	// The time limit ends a run that never starts the expected children.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	children := 2
	if fakes {
		children = 3
	}
	fake := &stackFake{cancel: cancel, stopAt: children}
	allocator := func(port int) (int, error) {
		if busy && port == 8089 {
			return 42089, nil
		}
		return port, nil
	}
	var out bytes.Buffer
	if err := Run(ctx, Options{Dir: root, NoWeb: true, Out: &out, Starter: fake, NoColor: true, PortAllocator: allocator}, fake); err != nil {
		t.Fatalf("Run: %v\n%s", err, &out)
	}
	return root, fake, out.String()
}

func processNamed(fake *stackFake, args ...string) (exec.Cmd, bool) {
	for _, c := range fake.commands {
		if c.Name == "go" && reflect.DeepEqual(c.Args, args) {
			return c, true
		}
	}
	return exec.Cmd{}, false
}

func TestDevFakesProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		busy bool
		port string
	}{
		{name: "first choice", port: "8089"},
		{name: "8089 in use", busy: true, port: "42089"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, fake, _ := fakesRun(t, true, tc.busy)
			fakes, ok := processNamed(fake, "run", "./cmd/fakes")
			if !ok {
				t.Fatalf("no process fakes: %v", fake.events)
			}
			if fakes.Dir != filepath.Join(root, "api") {
				t.Errorf("fakes directory = %q, want api", fakes.Dir)
			}
			for _, want := range []string{"SPINUP_ENV=dev", "SPINUP_DEV_FAKES_ADDR=127.0.0.1:" + tc.port} {
				if !slices.Contains(fakes.Env, want) {
					t.Errorf("fakes environment %v misses %s", fakes.Env, want)
				}
			}
			address := "SPINUP_DEV_FAKES=http://127.0.0.1:" + tc.port
			for _, args := range [][]string{{"run", "./cmd/api", "migrate", "up"}, {"tool", "-modfile=tools.mod", "air", "-c", ".air.toml"}, {"run", "./cmd/worker"}} {
				c, ok := processNamed(fake, args...)
				if !ok {
					t.Fatalf("no command %v: %v", args, fake.events)
				}
				if !slices.Contains(c.Env, address) {
					t.Errorf("command %v environment %v misses %s", args, c.Env, address)
				}
			}
			var state map[string]map[string]int
			data, err := os.ReadFile(filepath.Join(root, ".spinup/dev.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			if got := strconv.Itoa(state["fakes"]["port"]); got != tc.port {
				t.Errorf("state fakes port = %s, want %s: %s", got, tc.port, data)
			}
			// The supervisor prints the addresses once the processes are ready. The fake
			// starter ends the run first, so the test prints the addresses of the state.
			var ports Ports
			if err := json.Unmarshal(data, &ports); err != nil {
				t.Fatal(err)
			}
			var printed bytes.Buffer
			printURLs(&printed, ports, false, false)
			if !strings.Contains(printed.String(), "Fakes    http://127.0.0.1:"+tc.port+"\n") {
				t.Errorf("printed addresses miss the fakes:\n%s", &printed)
			}
		})
	}
}

func TestDevFakesAbsent(t *testing.T) {
	t.Parallel()
	root, fake, out := fakesRun(t, false, false)
	if _, ok := processNamed(fake, "run", "./cmd/fakes"); ok {
		t.Fatalf("process fakes started with no api/cmd/fakes/main.go: %v", fake.events)
	}
	for _, c := range fake.commands {
		for _, entry := range c.Env {
			if strings.HasPrefix(entry, "SPINUP_DEV_FAKES") {
				t.Errorf("command %s %v has %s", c.Name, c.Args, entry)
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(root, ".spinup/dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fakes") {
		t.Errorf("state has a port for the fakes: %s", data)
	}
	var ports Ports
	if err := json.Unmarshal(data, &ports); err != nil {
		t.Fatal(err)
	}
	var printed bytes.Buffer
	printURLs(&printed, ports, false, false)
	if strings.Contains(out+printed.String(), "Fakes") {
		t.Errorf("printed a fakes address:\n%s%s", out, &printed)
	}
}

// TestDevNeverSetsWebhookOrigin pins ADR 0044 section 8.3. The test sets the variable in
// the shell, so it cannot run in parallel.
func TestDevNeverSetsWebhookOrigin(t *testing.T) {
	t.Setenv("WEBHOOK_ORIGIN", "https://tunnel.example.test")
	for _, fakes := range []bool{false, true} {
		_, fake, _ := fakesRun(t, fakes, false)
		for _, c := range fake.commands {
			if c.ReplaceEnv {
				t.Errorf("command %s %v replaces the shell environment, so the shell WEBHOOK_ORIGIN is lost", c.Name, c.Args)
			}
			for _, entry := range c.Env {
				if strings.HasPrefix(entry, "WEBHOOK_ORIGIN=") {
					t.Errorf("fakes=%v: command %s %v has %s", fakes, c.Name, c.Args, entry)
				}
			}
		}
		if got := os.Getenv("WEBHOOK_ORIGIN"); got != "https://tunnel.example.test" {
			t.Errorf("the shell WEBHOOK_ORIGIN changed to %q", got)
		}
	}
}
