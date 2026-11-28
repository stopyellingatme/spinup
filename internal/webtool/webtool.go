package webtool

import (
	"path/filepath"

	"github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

// BuildDir is the name of the build output directory, relative to web/.
const BuildDir = "build"

// ClientDir returns the directory of the client assets inside a build output
// directory. adapter-static writes the client assets to the build directory
// itself, so ClientDir returns build. The error result stays for the seam of
// ADR 0038, where another frontend can use a different layout.
func ClientDir(build string) (string, error) {
	return build, nil
}

// Tool describes the bun tooling and the client generator of a web app.
type Tool struct{ client string }

// manager is the only JavaScript tool (ADR 0041).
const manager = "bun"

// For selects tooling from answers. Only the answer api_client selects
// anything. An old answer for the package manager is ignored: bun is the only tool.
// A missing answer selects the openapi-fetch client.
func For(answers map[string]any) Tool {
	t := Tool{client: "openapi-fetch"}
	if answers["api_client"] == "heyapi" {
		t.client = "heyapi"
	}
	return t
}

// FromLock selects tooling from the answers of a lock. A nil lock selects the
// defaults. Like For, it always returns a bun tool.
func FromLock(lock *manifest.Lock) Tool {
	if lock == nil {
		return For(nil)
	}
	return For(lock.Answers)
}

// Name returns the executable of the JavaScript tool. It is always bun.
func (t Tool) Name() string { return manager }

// HeyAPI reports whether the app uses the generated heyapi client.
func (t Tool) HeyAPI() bool { return t.client == "heyapi" }

// Lockfile returns the lockfile name, relative to web/.
func (t Tool) Lockfile() string { return "bun.lock" }

// Install installs dependencies, with optional frozen and offline flags.
func (t Tool) Install(frozen, offline bool) exec.Cmd {
	args := []string{"install"}
	if frozen {
		args = append(args, "--frozen-lockfile")
	}
	if offline {
		args = append(args, "--offline")
	}
	return exec.Cmd{Name: manager, Args: args}
}

// RefreshLockWith regenerates the lockfile after an upgrade changes
// dependencies, optionally offline.
func (t Tool) RefreshLockWith(offline bool) exec.Cmd {
	c := exec.Cmd{Name: manager, Args: []string{"install", "--lockfile-only"}}
	if offline {
		c.Args = append(c.Args, "--offline")
	}
	return c
}

// Run runs a package script with optional arguments in the bun runtime.
func (t Tool) Run(script string, args ...string) exec.Cmd {
	return exec.Cmd{Name: manager, Args: append([]string{"--bun", "run", script}, args...)}
}

// Exec runs an installed binary without downloading a missing package.
func (t Tool) Exec(binary string, args ...string) exec.Cmd {
	return exec.Cmd{Name: "bunx", Args: append([]string{"--bun", "--no-install", binary}, args...)}
}

// Dlx runs a package executable, downloading it when necessary.
func (t Tool) Dlx(pkg string, args ...string) exec.Cmd {
	return exec.Cmd{Name: "bunx", Args: append([]string{"--bun", pkg}, args...)}
}

// InWeb runs a command in web/, where the lockfile is.
func (t Tool) InWeb(root string, c exec.Cmd) exec.Cmd {
	c.Dir = filepath.Join(root, "web")
	return c
}

// ClientOutput returns the generated client path relative to web/.
func (t Tool) ClientOutput() string {
	if t.HeyAPI() {
		return "src/lib/api/client"
	}
	return "src/lib/api/schema.d.ts"
}

// Client returns the generator command. Output can be absolute for drift checks.
func (t Tool) Client(output string) exec.Cmd {
	if t.HeyAPI() {
		return t.Exec("openapi-ts", "--input", "../api/openapi/bundle.gen.yaml", "--output", output)
	}
	return t.Schema(output)
}

// Schema generates the shared types used by the resource pages.
func (t Tool) Schema(output string) exec.Cmd {
	return t.Exec("openapi-typescript", "../api/openapi/bundle.gen.yaml", "-o", output)
}
