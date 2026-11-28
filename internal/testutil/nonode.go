package testutil

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	spexec "github.com/stopyellingatme/spinup/internal/exec"
)

// The helpers in this file keep Node out of the tests (ADR 0039 section 12.11.1 and ADR 0041
// section 17.7). NoNodeEnv builds the environment of one run with bun and no Node.
// NoNodeGuard puts spies first on PATH for a whole test process.

// guardTools are the names that NoNodeGuard and WriteSpies replace with a spy.
var guardTools = []string{"node", "npm", "npx", "corepack", "pnpm"}

// guardTry is the Try line of a test that called a guarded tool.
const guardTry = "Try: run each JavaScript tool as bun --bun or bunx --bun. A test in this repository must never call Node"

// NoNodeGuard runs the tests of a package with a spy for node, npm, npx, corepack, and pnpm
// first on PATH. Each spy appends its argv to a log file and exits with code 127. When the log
// is not empty after m.Run, NoNodeGuard prints the log and returns 1. Otherwise it returns the
// code of m.Run. Use it in TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testutil.NoNodeGuard(m)) }
//
// Each package runs in its own process with its own spy directory and log. A child process
// inherits the PATH, so a tool that a child starts also reaches a spy.
func NoNodeGuard(m *testing.M) int {
	return guard(m.Run, os.Stderr)
}

// guard is NoNodeGuard with the test run and the error output as arguments.
func guard(run func() int, stderr io.Writer) int {
	dir, err := os.MkdirTemp("", "spinup-nonode-guard-")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "no-node guard: create the spy directory: %v\nTry: check the free disk space and the permissions of %s\n", err, os.TempDir())
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	bin, log, err := WriteSpies(dir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "no-node guard: %v\n", err)
		return 1
	}
	old, had := os.LookupEnv("PATH")
	path := bin
	if old != "" {
		path += string(os.PathListSeparator) + old
	}
	if err := os.Setenv("PATH", path); err != nil {
		_, _ = fmt.Fprintf(stderr, "no-node guard: set PATH: %v\nTry: check the environment of the test process\n", err)
		return 1
	}
	defer func() {
		if had {
			_ = os.Setenv("PATH", old)
		} else {
			_ = os.Unsetenv("PATH")
		}
	}()
	code := run()
	calls, err := SpyCalls(log)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "no-node guard: %v\n", err)
		return 1
	}
	if calls != "" {
		_, _ = fmt.Fprintf(stderr, "no-node guard: a test called a blocked tool. The spy log %s holds:\n%s%s\n", log, calls, guardTry)
		return 1
	}
	return code
}

// WriteSpies writes a spy for node, npm, npx, corepack, and pnpm to dir/bin and creates the empty
// log dir/spy.log. Each spy appends one line with its path and arguments to the log and exits
// with code 127. On Windows each spy is a .cmd file. Put bin first on PATH, and read the log
// with SpyCalls.
func WriteSpies(dir string) (bin, log string, err error) {
	bin = filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return "", "", fmt.Errorf("create the spy directory: %w\nTry: check the permissions of %s", err, dir)
	}
	log = filepath.Join(dir, "spy.log")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		return "", "", fmt.Errorf("create the spy log: %w\nTry: check the permissions of %s", err, dir)
	}
	suffix, body := "", spyScript(log)
	if runtime.GOOS == "windows" {
		suffix, body = ".cmd", spyBatch(log)
	}
	for _, tool := range guardTools {
		if err := spexec.WriteExecutable(filepath.Join(bin, tool+suffix), []byte(body), 0o755); err != nil {
			return "", "", fmt.Errorf("write the spy %s: %w\nTry: check the permissions of %s", tool, err, bin)
		}
	}
	return bin, log, nil
}

// SpyCalls returns the content of a spy log.
func SpyCalls(log string) (string, error) {
	data, err := os.ReadFile(log)
	if err != nil {
		return "", fmt.Errorf("read the spy log: %w\nTry: keep the spy directory until the check reads the log", err)
	}
	return string(data), nil
}

// spyScript is the shell form of a spy. It is a shell script, not Node.
func spyScript(log string) string {
	return "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> " + shellQuote(log) + "\nexit 127\n"
}

// spyBatch is the cmd.exe form of a spy. A percent sign in a batch file needs a second one.
// %~dpn0 is the path of the spy without the .cmd suffix, so a log line has the same form on
// each system: the path of the tool, a space, and the arguments.
func spyBatch(log string) string {
	return "@echo off\r\n>>\"" + strings.ReplaceAll(log, "%", "%%") + "\" echo %~dpn0 %*\r\nexit /b 127\r\n"
}

// blockedTools are the names that a no-node PATH must not resolve to a real tool.
var blockedTools = []string{"node", "nodejs", "npm", "npx", "corepack", "pnpm", "pnpx", "yarn", "yarnpkg"}

// NoNode is the environment of a run with bun and no Node.
type NoNode struct {
	// Env is the full environment list: the base list with PATH, the bun cache, and the
	// proxy variables replaced.
	Env []string
	// Log is the path of the spy log. Each call of the spy node appends one line.
	Log string
}

// NoNodeEnv builds the environment of a run with bun and no Node under a new temporary directory.
// bun is the absolute path of the bun to use. base is the environment to start from (for
// example os.Environ()). If base has no BUN_INSTALL_CACHE_DIR, the run gets a new empty cache.
func NoNodeEnv(t testing.TB, bun string, base []string) NoNode {
	t.Helper()
	n, err := BuildNoNode(t.TempDir(), bun, base)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// AssertNoNodeCalls fails the test with the log content when the spy node was called.
func (n NoNode) AssertNoNodeCalls(t testing.TB) {
	t.Helper()
	calls, err := n.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if calls != "" {
		t.Fatalf("a no-node run called a blocked tool:\n%s%s", calls, guardTry)
	}
}

// Calls returns the content of the spy log.
func (n NoNode) Calls() (string, error) {
	return SpyCalls(n.Log)
}

// BuildNoNode is the form of NoNodeEnv that returns an error. dir must be a new directory.
// Scripts use it.
func BuildNoNode(dir, bun string, base []string) (NoNode, error) {
	if !filepath.IsAbs(bun) {
		return NoNode{}, fmt.Errorf("build a no-node environment: the bun path %q is not absolute\nTry: pass the path that FindBun returns", bun)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return NoNode{}, fmt.Errorf("build a no-node environment: %w\nTry: check the permissions of %s", err, dir)
	}
	log := filepath.Join(dir, "spy.log")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		return NoNode{}, fmt.Errorf("create the spy log: %w\nTry: check the permissions of %s", err, dir)
	}
	spy := spyScript(log)
	for _, name := range blockedTools {
		if err := spexec.WriteExecutable(filepath.Join(bin, name), []byte(spy), 0o755); err != nil {
			return NoNode{}, fmt.Errorf("write the spy %s: %w\nTry: check the permissions of %s", name, err, bin)
		}
	}
	for _, name := range []string{"bun", "bunx"} {
		if err := os.Symlink(bun, filepath.Join(bin, name)); err != nil {
			return NoNode{}, fmt.Errorf("link %s: %w\nTry: check symlink support in %s", name, err, bin)
		}
	}

	path := lookupEnv(base, "PATH")
	parts := []string{bin}
	for index, entry := range filepath.SplitList(path) {
		shadow, err := shadowDir(entry, filepath.Join(dir, fmt.Sprintf("shadow-%d", index)))
		if err != nil {
			return NoNode{}, err
		}
		parts = append(parts, shadow)
	}

	cache := lookupEnv(base, "BUN_INSTALL_CACHE_DIR")
	if cache == "" {
		cache = filepath.Join(dir, "bun-cache")
		if err := os.MkdirAll(cache, 0o755); err != nil {
			return NoNode{}, fmt.Errorf("create the bun cache: %w\nTry: check the permissions of %s", err, dir)
		}
	}
	set := map[string]string{
		"PATH":                  strings.Join(parts, string(os.PathListSeparator)),
		"BUN_INSTALL_CACHE_DIR": cache,
	}
	for key, value := range ProxyBlock() {
		set[key] = value
	}
	env := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := set[key]; !ok {
			env = append(env, entry)
		}
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		env = append(env, key+"="+set[key])
	}
	return NoNode{Env: env, Log: log}, nil
}

// ProxyBlock returns the variables that block the network of bun (ADR 0039 section 12.4.1).
func ProxyBlock() map[string]string {
	return map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:9",
		"HTTP_PROXY":  "http://127.0.0.1:9",
		"https_proxy": "http://127.0.0.1:9",
		"http_proxy":  "http://127.0.0.1:9",
		"NO_PROXY":    "",
		"no_proxy":    "",
	}
}

// shadowDir returns dir when it holds no blocked tool. Otherwise it fills shadow with a link to
// every other executable of dir and returns shadow.
func shadowDir(dir, shadow string) (string, error) {
	if dir == "" {
		return dir, nil
	}
	// A directory that does not exist or cannot be read holds no tool to block, so it stays.
	entries, _ := os.ReadDir(dir)
	blocked := false
	for _, entry := range entries {
		if isBlocked(entry.Name()) {
			blocked = true
			break
		}
	}
	if !blocked {
		return dir, nil
	}
	if err := os.MkdirAll(shadow, 0o755); err != nil {
		return "", fmt.Errorf("create the shadow of %s: %w\nTry: check the permissions of %s", dir, err, filepath.Dir(shadow))
	}
	for _, entry := range entries {
		name := entry.Name()
		source := filepath.Join(dir, name)
		if isBlocked(name) || !isExecutable(source) {
			continue
		}
		if err := os.Symlink(source, filepath.Join(shadow, name)); err != nil {
			return "", fmt.Errorf("link %s into the shadow: %w\nTry: check symlink support in %s", source, err, shadow)
		}
	}
	return shadow, nil
}

func isBlocked(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return slices.Contains(blockedTools, name)
}

func lookupEnv(env []string, key string) string {
	value := ""
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value = v
		}
	}
	return value
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
