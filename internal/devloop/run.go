package devloop

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stopyellingatme/spinup/internal/doctor"
	_ "github.com/stopyellingatme/spinup/internal/doctor/quick" // Register development prerequisites.
	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/modules"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/services"
	"github.com/stopyellingatme/spinup/internal/stackversions"
	"github.com/stopyellingatme/spinup/internal/webtool"
)

// Options controls the local development stack.
type Options struct {
	// Dir selects a directory within the application.
	Dir string
	// NoWeb skips Vite and the web prerequisites.
	NoWeb bool
	// NoInfra skips Docker startup and shutdown. It also skips the sidecar services.
	NoInfra bool
	// NoServices skips the sidecar services that spinup.toml declares.
	NoServices bool
	// NoWorker skips the jobs worker when the jobs module is on.
	NoWorker bool
	// LGTM enables the pinned local monitoring container.
	LGTM bool
	// Down stops infrastructure owned by this run on exit.
	Down bool
	// NoColor disables colors in process prefixes.
	NoColor bool
	// Port and APIPort select preferred ports. Zero selects the defaults.
	Port, APIPort int
	// Watch selects air or wgo. The default is air.
	Watch string
	// Out receives prerequisite results, URLs, and child output.
	Out io.Writer
	// Starter overrides OSStarter for embedded callers and lifecycle tests.
	Starter Starter
	// PortAllocator overrides local TCP probing for embedded callers.
	PortAllocator func(int) (int, error)

	// watchInterval and watchDebounce override the watcher timing in tests.
	watchInterval, watchDebounce time.Duration
}

// Endpoint records one local development port.
type Endpoint struct {
	// Port is the service port on localhost.
	Port int `json:"port"`
}

// Ports records the local service endpoints in .spinup/dev.json.
type Ports struct {
	// API is the Go HTTP endpoint.
	API Endpoint `json:"api"`
	// Web is the Vite endpoint, or zero when disabled.
	Web Endpoint `json:"web"`
	// Mailpit is the mail inspection endpoint.
	Mailpit Endpoint `json:"mailpit"`
	// Grafana is the monitoring endpoint, or zero when disabled.
	Grafana Endpoint `json:"grafana"`
	// Fakes is the endpoint of the process fakes (ADR 0046 section 5). It is zero, and
	// absent from the file, when the app has no api/cmd/fakes/main.go.
	Fakes Endpoint `json:"fakes,omitzero"`
}

// fakesProgram is the dev program of the vendor fakes, relative to the app root.
const fakesProgram = "api/cmd/fakes/main.go"

// hasFakes reports whether the app owns the dev program of the vendor fakes.
func hasFakes(root string) bool {
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(fakesProgram)))
	return err == nil && !info.IsDir()
}

// Run checks prerequisites and runs infrastructure, migrations, and dev processes.
func Run(ctx context.Context, o Options, runner exec.Runner) (runErr error) {
	if err := validate(o, runtime.GOOS); err != nil {
		return err
	}
	if runner == nil {
		runner = exec.OSRunner{}
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	// Commands, watchers, and child log lines share the same output lock.
	o.Out = &lockedWriter{out: o.Out}
	if o.Dir == "" {
		o.Dir = "."
	}
	root, err := project.FindRoot(o.Dir)
	if err != nil {
		return err
	}
	behavior := 1
	var cfg *project.Config
	if loaded, err := project.Load(root); err == nil {
		cfg = loaded
		behavior = cfg.EffectiveBehaviorVersion()
	}
	var declared []services.Service
	appName := ""
	if cfg != nil {
		declared, appName = cfg.Services, cfg.App.Name
	}
	runServices := len(declared) > 0 && !o.NoServices && !o.NoInfra
	runWorker := modules.Enabled(cfg, "jobs") && !o.NoWorker
	lock, err := manifest.Load(filepath.Join(root, project.LockFile))
	if err != nil {
		return err
	}
	hasWeb := slices.Contains(lock.Packs, "web") && !o.NoWeb
	if o.Watch == "" {
		o.Watch = "air"
	}
	if o.Watch == "wgo" {
		if err := requireWGO(root); err != nil {
			return err
		}
	}
	if err := prerequisites(ctx, root, o, hasWeb, runner); err != nil {
		return err
	}
	if needsWebInstall(root, hasWeb) {
		tool := webtool.FromLock(lock)
		install := tool.InWeb(root, tool.Install(true, false))
		install.Stdout = o.Out
		install.Stderr = o.Out
		if err := runCommand(ctx, runner, install); err != nil {
			return err
		}
	}
	running := map[string]int{}
	if !o.NoInfra {
		base := []string{"compose", "-f", "deploy/compose.dev.yml", "--project-directory", root, "--env-file", filepath.Join(root, ".env")}
		running = publishedPorts(ctx, runner, base, root)
	}
	reserved := make([]int, 0, len(declared))
	for _, s := range declared {
		reserved = append(reserved, s.DevPort)
	}
	runFakes := hasFakes(root)
	ports, err := allocate(o, hasWeb, runFakes, running, reserved)
	if err != nil {
		return err
	}
	if err := writeState(root, ports); err != nil {
		return err
	}
	compose, err := composeArgs(root, o, ports)
	if err != nil {
		return err
	}
	up := []string{"up", "-d", "--wait"}
	if runServices {
		if err := writeServicesCompose(root, appName, declared, o.LGTM); err != nil {
			return err
		}
		compose = withServices(compose)
		up = []string{"up", "--build", "-d", "--wait"}
	}
	if !o.NoInfra {
		if o.Down {
			defer func() {
				downCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				if err := runCommand(downCtx, runner, exec.Cmd{Name: "docker", Args: append(slices.Clone(compose), "down"), Dir: root, Stdout: o.Out, Stderr: o.Out}); err != nil {
					runErr = errors.Join(runErr, err)
				}
			}()
		}
		if err := runCommand(ctx, runner, exec.Cmd{Name: "docker", Args: append(slices.Clone(compose), up...), Dir: root, Stdout: o.Out, Stderr: o.Out}); err != nil {
			return err
		}
	}
	// The API trusts PUBLIC_ORIGIN for form-action calls from SvelteKit (kit auth), so it must
	// match the web dev server, even when the web port moved.
	apiEnv := []string{"SPINUP_ENV=dev", "SPINUP_BEHAVIOR_VERSION=" + strconv.Itoa(behavior), "PORT=" + strconv.Itoa(ports.API.Port), "PUBLIC_ORIGIN=http://localhost:" + strconv.Itoa(ports.Web.Port)}
	if o.LGTM {
		apiEnv = append(apiEnv, "OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318")
	}
	// The API and the worker reach each declared service on its dev port, also when this
	// run does not start the services, so a service that runs elsewhere still works.
	apiEnv = append(apiEnv, serviceEnv(declared)...)
	// The adapters reach the vendor fakes in dev through SPINUP_DEV_FAKES (ADR 0046 section 5.3).
	// The dev loop never sets WEBHOOK_ORIGIN (ADR 0044 section 8.3).
	fakesAddr := "127.0.0.1:" + strconv.Itoa(ports.Fakes.Port)
	if runFakes {
		apiEnv = append(apiEnv, "SPINUP_DEV_FAKES=http://"+fakesAddr)
	}
	if err := runCommand(ctx, runner, exec.Cmd{Name: "go", Args: []string{"run", "./cmd/api", "migrate", "up"}, Dir: filepath.Join(root, "api"), Env: apiEnv, Stdout: o.Out, Stderr: o.Out}); err != nil {
		return err
	}
	apiArgs := []string{"tool", "-modfile=tools.mod", "air", "-c", ".air.toml"}
	if o.Watch == "wgo" {
		apiArgs = []string{"tool", "-modfile=tools.mod", "wgo", "run", "./cmd/api"}
	}
	var processes []Process
	if runFakes {
		// The fakes start first, so the API finds them. A Go change does not restart them:
		// a fake keeps its state while the API reloads.
		processes = append(processes, Process{Name: "fakes", Dir: filepath.Join(root, "api"), Cmd: exec.Cmd{Name: "go", Args: []string{"run", "./cmd/fakes"}, Env: []string{"SPINUP_ENV=dev", "SPINUP_DEV_FAKES_ADDR=" + fakesAddr}}, Restart: true})
	}
	processes = append(processes, Process{Name: "api", Dir: filepath.Join(root, "api"), Cmd: exec.Cmd{Name: "go", Args: apiArgs, Env: apiEnv}, Restart: true})
	var reload chan struct{}
	if runWorker {
		reload = make(chan struct{}, 1)
		processes = append(processes, Process{Name: "worker", Dir: filepath.Join(root, "api"), Cmd: exec.Cmd{Name: "go", Args: []string{"run", "./cmd/worker"}, Env: slices.Clone(apiEnv)}, Restart: true, Reload: reload})
	}
	if hasWeb {
		tool := webtool.FromLock(lock)
		cmd := tool.InWeb(root, tool.Run("dev", "--port", strconv.Itoa(ports.Web.Port), "--strictPort"))
		cmd.Env = []string{"API_URL=http://localhost:" + strconv.Itoa(ports.API.Port), "PUBLIC_ORIGIN=http://localhost:" + strconv.Itoa(ports.Web.Port)}
		processes = append(processes, Process{Name: "web", Dir: cmd.Dir, Cmd: cmd, Restart: true})
	}
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchDone := make(chan error, 1)
	if reload != nil {
		// Air rebuilds the API after a Go change. The worker runs with go run, so the
		// dev command starts it again after the same change.
		go (goWatcher{Root: root, Reload: reload, Out: o.Out, Interval: o.watchInterval, Debounce: o.watchDebounce}).Run(watchCtx)
	}
	go func() {
		err := (Watcher{Root: root, Runner: runner, Out: o.Out, ServiceOpenAPI: serviceOpenAPI(declared), Interval: o.watchInterval, Debounce: o.watchDebounce}).Run(watchCtx)
		watchDone <- err
		if err != nil {
			cancel()
		}
	}()
	err = (Supervisor{Starter: o.Starter, Out: o.Out, NoColor: o.NoColor, OnReady: func() { printURLs(o.Out, ports, hasWeb, o.LGTM) }}).Run(watchCtx, processes)
	cancel()
	watchErr := <-watchDone
	return errors.Join(err, watchErr)
}

func needsWebInstall(root string, hasWeb bool) bool {
	if !hasWeb {
		return false
	}
	_, err := os.Stat(filepath.Join(root, "web", "node_modules"))
	return os.IsNotExist(err)
}

func validate(o Options, platform string) error {
	if platform == "windows" {
		return fmt.Errorf("spinup dev requires Unix process groups\nTry: use WSL2 on Windows")
	}
	if o.Watch != "" && o.Watch != "air" && o.Watch != "wgo" {
		return fmt.Errorf("unknown dev watcher %q\nTry: use --watch air or --watch wgo", o.Watch)
	}
	for _, port := range []int{o.Port, o.APIPort} {
		if port < 0 || port > 65535 {
			return fmt.Errorf("invalid development port %d\nTry: choose a port from 1 through 65535", port)
		}
	}
	return nil
}
func requireWGO(root string) error {
	path := filepath.Join(root, "api/tools.mod")
	data, err := os.ReadFile(path)
	if err == nil {
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		block := false
		for scanner.Scan() {
			line, _, _ := strings.Cut(scanner.Text(), "//")
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			if fields[0] == "tool" && len(fields) > 1 {
				if fields[1] == "(" {
					block = true
					continue
				}
				if strings.HasSuffix(strings.Trim(fields[1], "\""), "/wgo") {
					return nil
				}
			} else if block {
				if fields[0] == ")" {
					block = false
					continue
				}
				if strings.HasSuffix(strings.Trim(fields[0], "\""), "/wgo") {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("cannot use wgo: api/tools.mod does not declare a wgo tool\nTry: use --watch air or declare wgo in api/tools.mod")
}
func prerequisites(ctx context.Context, root string, o Options, web bool, runner exec.Runner) error {
	c := &doctor.Context{Root: root, Quick: true, Deps: map[string]any{"runner": runner, "web": web, "no-infra": o.NoInfra, "relocate-ports": true, "api-port": o.APIPort, "web-port": o.Port}}
	for _, check := range doctor.Checks(doctor.Local, true) {
		result := check.Run(ctx, c)
		_, _ = fmt.Fprintf(o.Out, "%s\t%s\t%s\n", result.Status, check.ID, result.Message)
		if result.Status == doctor.Fail {
			return fmt.Errorf("dev prerequisite %s failed: %s\nTry: %s", check.ID, result.Message, result.Try)
		}
	}
	return nil
}

// allocate picks the local ports. running holds the host ports that the app's own running
// Compose services already publish (see publishedPorts); those are reused without a probe.
// reserved holds the dev ports of the sidecar services. The API and web ports never take them.
// fakes adds the endpoint of the vendor fakes, with 8089 as the first choice.
func allocate(o Options, web, fakes bool, running map[string]int, reserved []int) (Ports, error) {
	api, front := o.APIPort, o.Port
	if api == 0 {
		api = 8080
	}
	if front == 0 {
		front = 5173
	}
	ports := Ports{API: Endpoint{api}}
	if !o.NoInfra {
		ports.Mailpit.Port = 8025
	}
	if web {
		ports.Web.Port = front
	}
	if o.LGTM {
		ports.Grafana.Port = 3000
	}
	endpoints := []*Endpoint{&ports.API}
	if web {
		endpoints = append(endpoints, &ports.Web)
	}
	if !o.NoInfra {
		endpoints = append(endpoints, &ports.Mailpit)
	}
	if o.LGTM && !o.NoInfra {
		endpoints = append(endpoints, &ports.Grafana)
	}
	if fakes {
		ports.Fakes.Port = 8089
		endpoints = append(endpoints, &ports.Fakes)
	}
	free := o.PortAllocator
	if free == nil {
		free = FreePort
	}
	used := map[int]bool{}
	for _, port := range reserved {
		used[port] = true
	}
	held := map[*Endpoint]int{&ports.Mailpit: running["mailpit:8025"], &ports.Grafana: running["otel-lgtm:3000"]}
	for _, endpoint := range endpoints {
		if port := held[endpoint]; port > 0 && !used[port] {
			endpoint.Port = port
			used[port] = true
			continue
		}
		preferred := endpoint.Port
		if used[preferred] {
			preferred = 0
		}
		for {
			port, err := free(preferred)
			if err != nil {
				return Ports{}, err
			}
			if !used[port] {
				endpoint.Port = port
				used[port] = true
				break
			}
			preferred = 0
		}
	}
	return ports, nil
}
func writeState(root string, ports Ports) error {
	data, err := json.MarshalIndent(ports, "", "  ")
	if err != nil {
		return err
	}
	return writeDevFile(root, "dev.json", append(data, '\n'))
}
func writeDevFile(root, name string, data []byte) error {
	directory := filepath.Join(root, ".spinup")
	if err := os.MkdirAll(directory, 0755); err != nil {
		return fmt.Errorf("create dev directory: %w\nTry: check project permissions", err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
		return fmt.Errorf("write dev %s: %w\nTry: check project permissions", name, err)
	}
	return nil
}
func composeArgs(root string, o Options, ports Ports) ([]string, error) {
	args := []string{"compose", "-f", "deploy/compose.dev.yml"}
	if o.NoInfra {
		return args, nil
	}
	if ports.Mailpit.Port != 8025 {
		// Compose normally appends ports. !override replaces the managed list.
		data := fmt.Sprintf("services:\n  mailpit:\n    ports: !override\n      - \"127.0.0.1:%d:8025\"\n      - \"127.0.0.1:1025:1025\"\n", ports.Mailpit.Port)
		if err := writeDevFile(root, "compose.ports.yml", []byte(data)); err != nil {
			return nil, err
		}
		args = append(args, "-f", ".spinup/compose.ports.yml")
	}
	if o.LGTM {
		stack, err := stackversions.Load()
		if err != nil {
			return nil, fmt.Errorf("load LGTM image: %w\nTry: run spinup doctor", err)
		}
		image, err := stack.Image("otel-lgtm")
		if err != nil {
			return nil, fmt.Errorf("load LGTM image: %w\nTry: run spinup doctor", err)
		}
		data := fmt.Sprintf("services:\n  otel-lgtm:\n    image: %s\n    ports:\n      - \"127.0.0.1:%d:3000\"\n      - \"127.0.0.1:4317:4317\"\n      - \"127.0.0.1:4318:4318\"\n", image.Ref(), ports.Grafana.Port)
		if err := writeDevFile(root, "compose.lgtm.yml", []byte(data)); err != nil {
			return nil, err
		}
		args = append(args, "-f", ".spinup/compose.lgtm.yml")
	}
	return append(args, "--project-directory", root, "--env-file", filepath.Join(root, ".env")), nil
}

// withServices adds the services Compose file after the other -f files, before
// --project-directory.
func withServices(args []string) []string {
	index := slices.Index(args, "--project-directory")
	if index < 0 {
		index = len(args)
	}
	return slices.Concat(args[:index], []string{"-f", servicesFile}, args[index:])
}
func runCommand(ctx context.Context, r exec.Runner, c exec.Cmd) error {
	result, err := r.Run(ctx, c)
	if err != nil {
		return fmt.Errorf("dev command failed: %w\nTry: inspect the command output and repeat spinup dev", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("dev command %s exited with code %d\nTry: inspect the command output and repeat spinup dev", c.String(), result.ExitCode)
	}
	return nil
}
func printURLs(out io.Writer, ports Ports, web, lgtm bool) {
	if web {
		_, _ = fmt.Fprintf(out, "App      http://localhost:%d\n", ports.Web.Port)
	}
	_, _ = fmt.Fprintf(out, "API      http://localhost:%d\n", ports.API.Port)
	if ports.Mailpit.Port != 0 {
		_, _ = fmt.Fprintf(out, "Mailpit  http://localhost:%d\n", ports.Mailpit.Port)
	}
	if lgtm {
		_, _ = fmt.Fprintf(out, "Grafana  http://localhost:%d\n", ports.Grafana.Port)
	}
	if ports.Fakes.Port != 0 {
		_, _ = fmt.Fprintf(out, "Fakes    http://127.0.0.1:%d\n", ports.Fakes.Port)
	}
}

type lockedWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *lockedWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(data)
}
