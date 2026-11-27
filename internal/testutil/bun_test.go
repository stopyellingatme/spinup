//go:build !windows

package testutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	spexec "github.com/stopyellingatme/spinup/internal/exec"
)

// fakeBun writes a shell script that prints version for --version.
func fakeBun(t *testing.T, dir, version string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bun")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo " + version + "; exit 0; fi\nexit 3\n"
	if err := spexec.WriteExecutable(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func floor(t *testing.T) string {
	t.Helper()
	value, err := BunFloor()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// isolateBunSearch removes the real bun from the search: an empty PATH and a new HOME.
func isolateBunSearch(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

func TestFindBunFloor(t *testing.T) {
	isolateBunSearch(t)
	base := t.TempDir()
	old := fakeBun(t, filepath.Join(base, "old"), "1.0.0")
	t.Setenv("SPINUP_BUN", old)
	if path, ok := FindBun(t); ok {
		t.Fatalf("FindBun accepted %s with version 1.0.0, want a skip below the floor %s", path, floor(t))
	}

	good := fakeBun(t, filepath.Join(base, "good"), floor(t))
	t.Setenv("SPINUP_BUN", good)
	if path, ok := FindBun(t); !ok || path != good {
		t.Fatalf("FindBun = %q, %v, want %q, true", path, ok, good)
	}
	// A directory that holds bun works too.
	t.Setenv("SPINUP_BUN", filepath.Dir(good))
	if path, ok := FindBun(t); !ok || path != good {
		t.Fatalf("FindBun with a directory = %q, %v, want %q, true", path, ok, good)
	}
}

func TestFindBunOrder(t *testing.T) {
	isolateBunSearch(t)
	t.Setenv("SPINUP_BUN", "")
	base := t.TempDir()
	// An old bun first on PATH is skipped, and the next bun on PATH is used.
	oldDir, goodDir := filepath.Join(base, "old"), filepath.Join(base, "good")
	fakeBun(t, oldDir, "1.3.9")
	good := fakeBun(t, goodDir, floor(t)+"-canary.1")
	t.Setenv("PATH", oldDir+string(os.PathListSeparator)+goodDir)
	if path, ok := FindBun(t); !ok || path != good {
		t.Fatalf("FindBun on PATH = %q, %v, want %q, true", path, ok, good)
	}
	// With no bun on PATH, $HOME/.spinup-ci/bin/bun is the last choice.
	t.Setenv("PATH", oldDir)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ci := fakeBun(t, filepath.Join(home, ".spinup-ci", "bin"), floor(t))
	if path, ok := FindBun(t); !ok || path != ci {
		t.Fatalf("FindBun in HOME = %q, %v, want %q, true", path, ok, ci)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		version, floor string
		want           bool
	}{
		{"1.4.2", "1.4.2", true},
		{"1.4.10", "1.4.2", true},
		{"2.0.0", "1.4.2", true},
		{"1.3.9", "1.4.2", false},
		{"v1.4.2", "1.4.2", true},
		{"1.4.2-canary.3+abc", "1.4.2", true},
		{"bun", "1.4.2", false},
		{"", "1.4.2", false},
	} {
		if got := versionAtLeast(tc.version, tc.floor); got != tc.want {
			t.Errorf("versionAtLeast(%q, %q) = %v, want %v", tc.version, tc.floor, got, tc.want)
		}
	}
}

func runEnv(t *testing.T, env []string, name string, args ...string) (spexec.Result, error) {
	t.Helper()
	return spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{Name: name, Args: args, Env: env, ReplaceEnv: true})
}

func TestNoNodeEnv(t *testing.T) {
	base := t.TempDir()
	bun := fakeBun(t, filepath.Join(base, "bun"), floor(t))
	// A directory with a real-looking node and a tool next to it.
	tools := filepath.Join(base, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"node":   "#!/bin/sh\necho REAL NODE\n",
		"npm":    "#!/bin/sh\necho REAL NPM\n",
		"gofmt":  "#!/bin/sh\necho FAKE GOFMT\n",
		"README": "",
	} {
		mode := os.FileMode(0o755)
		if body == "" {
			mode = 0o644
		}
		if err := os.WriteFile(filepath.Join(tools, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	path := tools + string(os.PathListSeparator) + os.Getenv("PATH")
	env := append(os.Environ(), "PATH="+path, "BUN_INSTALL_CACHE_DIR=")
	n := NoNodeEnv(t, bun, env)
	bin := filepath.Dir(n.Log) + "/bin"

	for _, want := range []string{"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY="} {
		if !containsEntry(n.Env, want) {
			t.Errorf("env has no %q", want)
		}
	}
	if cache := lookupEnv(n.Env, "BUN_INSTALL_CACHE_DIR"); cache == "" || !strings.HasPrefix(cache, filepath.Dir(n.Log)) {
		t.Errorf("BUN_INSTALL_CACHE_DIR = %q, want a new cache under %s", cache, filepath.Dir(n.Log))
	}
	if strings.Contains(lookupEnv(n.Env, "PATH"), tools) {
		t.Errorf("PATH still holds %s, which has node", tools)
	}

	// The spy is found first.
	res, err := runEnv(t, n.Env, "sh", "-c", "command -v node")
	if err != nil || strings.TrimSpace(string(res.Stdout)) != bin+"/node" {
		t.Fatalf("command -v node = %q, %v, want %s/node", res.Stdout, err, bin)
	}
	// No PATH directory other than bin/ has a node.
	res, err = runEnv(t, n.Env, "sh", "-c", `IFS=:; for d in $PATH; do for b in node nodejs npm npx corepack pnpm pnpx yarn yarnpkg; do [ -x "$d/$b" ] && echo "$d/$b"; done; done; true`)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(res.Stdout)) {
		if filepath.Dir(line) != bin {
			t.Errorf("PATH lookup found %s outside the spy directory", line)
		}
	}
	// The shadow keeps the tool that sat next to node, and drops the file that is not executable.
	res, err = runEnv(t, n.Env, "sh", "-c", "gofmt")
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "FAKE GOFMT" {
		t.Fatalf("gofmt from the shadow = %q, %v", res.Stdout, err)
	}
	if _, err := runEnv(t, n.Env, "sh", "-c", "command -v README"); err == nil {
		t.Error("the shadow linked a file that is not executable")
	}
	// Each tool of the original PATH stays.
	for _, tool := range []string{"go", "gofmt", "git"} {
		if _, err := spexec.LookPath(tool); err != nil {
			continue
		}
		if res, err := runEnv(t, n.Env, "sh", "-c", "command -v "+tool); err != nil {
			t.Errorf("command -v %s under the no-node env: %v %s", tool, err, res.Stderr)
		}
	}
	// bun and bunx are links to the chosen bun.
	for _, name := range []string{"bun", "bunx"} {
		if target, err := os.Readlink(filepath.Join(bin, name)); err != nil || target != bun {
			t.Errorf("%s link = %q, %v, want %q", name, target, err, bun)
		}
	}

	// A clean run passes the check.
	n.AssertNoNodeCalls(t)

	// The spy exits 127 and writes the log.
	_, err = runEnv(t, n.Env, "node", "--version")
	var exitErr *spexec.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 127 {
		t.Fatalf("node --version = %v, want exit code 127", err)
	}
	calls, err := n.Calls()
	if err != nil || calls != bin+"/node --version\n" {
		t.Fatalf("spy log = %q, %v, want the node call", calls, err)
	}
	ft := &fakeTB{TB: t}
	n.AssertNoNodeCalls(ft)
	if !ft.failed || !strings.Contains(ft.message, "node --version") {
		t.Fatalf("AssertNoNodeCalls with a call: failed=%v message=%q", ft.failed, ft.message)
	}
}

func TestNoNodeEnvKeepsCache(t *testing.T) {
	bun := fakeBun(t, t.TempDir(), floor(t))
	cache := t.TempDir()
	n := NoNodeEnv(t, bun, []string{"PATH=/usr/bin:/bin", "BUN_INSTALL_CACHE_DIR=" + cache, "HTTPS_PROXY=http://proxy.example:3128"})
	if got := lookupEnv(n.Env, "BUN_INSTALL_CACHE_DIR"); got != cache {
		t.Errorf("BUN_INSTALL_CACHE_DIR = %q, want %q", got, cache)
	}
	if got := lookupEnv(n.Env, "HTTPS_PROXY"); got != "http://127.0.0.1:9" {
		t.Errorf("HTTPS_PROXY = %q, want the block", got)
	}
	if count := strings.Count(strings.Join(n.Env, "\n"), "HTTPS_PROXY="); count != 1 {
		t.Errorf("env has %d HTTPS_PROXY entries, want 1", count)
	}
}

func TestNoNodeEnvRealBun(t *testing.T) {
	bun := RequireBun(t)
	n := NoNodeEnv(t, bun, os.Environ())
	res, err := runEnv(t, n.Env, "bun", "--version")
	if err != nil || strings.TrimSpace(string(res.Stdout)) == "" {
		t.Fatalf("bun --version = %q, %v", res.Stdout, err)
	}
	res, err = runEnv(t, n.Env, "bun", "-e", "console.log(typeof Bun)")
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "object" {
		t.Fatalf("bun -e = %q, %v", res.Stdout, err)
	}
	n.AssertNoNodeCalls(t)
}

// TestNoNodeOfflineInstall installs the bun service template from a private copy of the real
// cache, with the network blocked and no Node.
func TestNoNodeOfflineInstall(t *testing.T) {
	bun := RequireBun(t)
	template := filepath.Join(RepoRoot(t), "internal", "gen", "service", "templates", "bun")
	work := t.TempDir()
	for _, name := range []string{"package.json", "bun.lock"} {
		if err := copyFile(filepath.Join(template, name), filepath.Join(work, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(t.TempDir(), "bun-cache")
	if err := CopyBunCache(filepath.Join(work, "bun.lock"), cache); err != nil {
		t.Skipf("the shared bun cache is cold: %v", err)
	}
	n := NoNodeEnv(t, bun, append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache))
	res, err := spexec.OSRunner{}.Run(context.Background(), spexec.Cmd{
		Name: "bun", Args: []string{"install", "--frozen-lockfile", "--offline"},
		Dir: work, Env: n.Env, ReplaceEnv: true,
	})
	if err != nil {
		t.Fatalf("bun install --offline: %v\n%s%s", err, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(work, "node_modules", "hono", "package.json")); err != nil {
		t.Fatalf("the install has no hono: %v", err)
	}
	n.AssertNoNodeCalls(t)
}

func TestWarmCache(t *testing.T) {
	source := t.TempDir()
	t.Setenv("BUN_INSTALL_CACHE_DIR", source)
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(source, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("hono@4.13.18@@@1/package.json", `{"name":"hono"}`)
	write("hono@4.13.1@@@1/package.json", `{"name":"hono","old":true}`)
	write("@types/bun@1.4.2@@@1/package.json", `{"name":"@types/bun"}`)
	write("left-pad@1.0.0@@@1/package.json", `{}`)
	write("aaaa.npm", "#!/usr/bin/env bun\nbun-npm-manifest-cache-v0.0.7\n\x00\x01https://registry.npmjs.org/hono/-/hono-4.13.18.tgz\x00")
	write("bbbb.npm", "\x00https://registry.npmjs.org/@types/bun/-/bun-1.4.2.tgz")
	write("cccc.npm", "\x00https://registry.npmjs.org/left-pad/-/left-pad-1.0.0.tgz")
	if err := os.Symlink("package.json", filepath.Join(source, "hono@4.13.18@@@1", "link.json")); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(t.TempDir(), "bun.lock")
	lockText := `{
  "lockfileVersion": 1,
  "workspaces": {
    "": {
      "name": "service",
      "dependencies": {
        "hono": "4.13.18",
      },
    },
  },
  "packages": {
    "@types/bun": ["@types/bun@1.4.2", "", {}, "sha512-x"],

    "hono": ["hono@4.13.18", "", {}, "sha512-y"],

    "local": ["local@workspace:packages/local"],
  }
}
`
	if err := os.WriteFile(lock, []byte(lockText), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "bun-cache")
	if got := WarmCache(t, lock, dst); got != dst {
		t.Fatalf("WarmCache = %q, want %q", got, dst)
	}
	for _, rel := range []string{"hono@4.13.18@@@1/package.json", "hono@4.13.18@@@1/link.json", "@types/bun@1.4.2@@@1/package.json", "aaaa.npm", "bbbb.npm"} {
		if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(rel))); err != nil {
			t.Errorf("copy has no %s: %v", rel, err)
		}
	}
	for _, rel := range []string{"hono@4.13.1@@@1", "left-pad@1.0.0@@@1", "cccc.npm"} {
		if _, err := os.Lstat(filepath.Join(dst, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("copy has %s, which the lockfile does not name (%v)", rel, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(dst, "hono@4.13.18@@@1", "link.json")); err != nil || target != "package.json" {
		t.Errorf("symlink copy = %q, %v", target, err)
	}
	// The copy is private: a write to it does not reach the source.
	if err := os.WriteFile(filepath.Join(dst, "hono@4.13.18@@@1", "package.json"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(source, "hono@4.13.18@@@1", "package.json")); string(data) != `{"name":"hono"}` {
		t.Errorf("source changed to %q", data)
	}

	// A cold cache fails with the package name and a Try line.
	if err := os.RemoveAll(filepath.Join(source, "@types")); err != nil {
		t.Fatal(err)
	}
	err := CopyBunCache(lock, filepath.Join(t.TempDir(), "cold"))
	if err == nil || !strings.Contains(err.Error(), "@types/bun@1.4.2") || !strings.Contains(err.Error(), "\nTry: run bun install once with the network") {
		t.Fatalf("cold cache error = %v, want the package name and a Try line", err)
	}
}

func TestLockPackagesRealLock(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(RepoRoot(t), "internal", "gen", "service", "templates", "bun", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(lockPackages(data), " ")
	want := "@types/bun@1.4.2 @types/node@26.6.11 bun-types@1.4.2 hono@4.13.18 typescript@6.0.3 undici-types@8.9.0"
	if got != want {
		t.Fatalf("lockPackages = %q, want %q", got, want)
	}
}

// TestCopyBunCacheKinds covers the entries that bun caches on a host and the entries that it
// never caches (ADR 0039 section 12.11). It needs no bun and no network.
func TestCopyBunCacheKinds(t *testing.T) {
	host := bunOS(runtime.GOOS)
	cpu := bunCPU(runtime.GOARCH)
	type entry struct {
		key, spec, meta string
	}
	cases := []struct {
		name    string
		entries []entry
		cache   []string // directories of the source cache
		copied  []string // directories that the copy must hold
		absent  []string // directories that the copy must not hold
		wantErr string   // a part of the error, or empty
	}{
		{
			name:    "plain",
			entries: []entry{{"hono", "hono@4.13.18", `{}`}},
			cache:   []string{"hono@4.13.18@@@1", "hono@4.13.1@@@1"},
			copied:  []string{"hono@4.13.18@@@1"},
			absent:  []string{"hono@4.13.1@@@1"},
		},
		{
			name:    "scoped",
			entries: []entry{{"@types/bun", "@types/bun@1.4.2", `{ "dependencies": { "bun-types": "1.4.2" } }`}},
			cache:   []string{"@types/bun@1.4.2@@@1"},
			copied:  []string{"@types/bun@1.4.2@@@1"},
		},
		{
			name: "host platform",
			entries: []entry{
				{"@x/bin-host", "@x/bin-host@1.0.0", `{ "os": "` + host + `", "cpu": ["` + cpu + `"] }`},
				{"@x/bin-not-other", "@x/bin-not-other@1.0.0", `{ "os": ["!plan9"] }`},
			},
			cache:  []string{"@x/bin-host@1.0.0@@@1", "@x/bin-not-other@1.0.0@@@1"},
			copied: []string{"@x/bin-host@1.0.0@@@1", "@x/bin-not-other@1.0.0@@@1"},
		},
		{
			name: "other platform is skipped",
			entries: []entry{
				{"hono", "hono@4.13.18", `{}`},
				{"@x/bin-plan9", "@x/bin-plan9@1.0.0", `{ "os": "plan9", "cpu": "` + cpu + `" }`},
				{"@x/bin-cpu", "@x/bin-cpu@1.0.0", `{ "os": "` + host + `", "cpu": ["mips", "s390x"] }`},
				{"@x/bin-wasm", "@x/bin-wasm@1.0.0", `{ "dependencies": { "tslib": "^2.8.1" }, "cpu": "none" }`},
				{"@x/bin-not-host", "@x/bin-not-host@1.0.0", `{ "os": ["!` + host + `"] }`},
			},
			cache:  []string{"hono@4.13.18@@@1"},
			copied: []string{"hono@4.13.18@@@1"},
		},
		{
			name: "bundled is skipped",
			entries: []entry{
				{"hono", "hono@4.13.18", `{}`},
				{"@x/bin-wasm/@emnapi/core", "@emnapi/core@1.11.3", `{ "dependencies": { "tslib": "^2.4.0" }, "bundled": true }`},
			},
			cache:  []string{"hono@4.13.18@@@1"},
			copied: []string{"hono@4.13.18@@@1"},
			absent: []string{"@emnapi"},
		},
		{
			name:    "prerelease by its hash",
			entries: []entry{{"@polka/url", "@polka/url@1.0.0-next.29", `{}`}},
			cache: []string{
				"@polka/url@1.0.0-1d148b7bc578d274@@@1",
				"@polka/url@1.0.0-" + fmt.Sprintf("%016x", wyhash11([]byte("next.28"))) + "@@@1",
				"@polka/url@1.0.0@@@1",
			},
			copied: []string{"@polka/url@1.0.0-1d148b7bc578d274@@@1"},
			absent: []string{
				"@polka/url@1.0.0-" + fmt.Sprintf("%016x", wyhash11([]byte("next.28"))) + "@@@1",
				"@polka/url@1.0.0@@@1",
			},
		},
		{
			name:    "prerelease missing",
			entries: []entry{{"@polka/url", "@polka/url@1.0.0-next.29", `{}`}},
			cache:   []string{"@polka/url@1.0.0@@@1"},
			wantErr: "no entry for @polka/url@1.0.0-next.29 (want the directory @polka/url@1.0.0-1d148b7bc578d274@@*)",
		},
		{
			name: "missing host entry",
			entries: []entry{
				{"hono", "hono@4.13.18", `{}`},
				{"@x/bin-host", "@x/bin-host@1.0.0", `{ "os": "` + host + `" }`},
			},
			cache:   []string{"hono@4.13.18@@@1"},
			wantErr: "no entry for @x/bin-host@1.0.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := t.TempDir()
			t.Setenv("BUN_INSTALL_CACHE_DIR", source)
			for _, dir := range tc.cache {
				path := filepath.Join(source, filepath.FromSlash(dir), "package.json")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var lines []string
			for _, e := range tc.entries {
				lines = append(lines, fmt.Sprintf("    %q: [%q, \"\", %s, \"sha512-x\"],\n", e.key, e.spec, e.meta))
			}
			lock := filepath.Join(t.TempDir(), "bun.lock")
			text := "{\n  \"lockfileVersion\": 1,\n  \"packages\": {\n" + strings.Join(lines, "\n") + "  }\n}\n"
			if err := os.WriteFile(lock, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "bun-cache")
			err := CopyBunCache(lock, dst)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "\nTry: run bun install once with the network") {
					t.Fatalf("CopyBunCache error = %v, want %q and a Try line", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CopyBunCache: %v", err)
			}
			for _, dir := range tc.copied {
				if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(dir), "package.json")); err != nil {
					t.Errorf("copy has no %s: %v", dir, err)
				}
			}
			for _, dir := range tc.absent {
				if _, err := os.Lstat(filepath.Join(dst, filepath.FromSlash(dir))); !os.IsNotExist(err) {
					t.Errorf("copy has %s (%v)", dir, err)
				}
			}
		})
	}
}

// TestWyhash11 checks the hash against the names of a real bun cache.
func TestWyhash11(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  uint64
	}{
		{"next.29", 0x1d148b7bc578d274},                 // @polka/url@1.0.0-next.29
		{"dev.20251116-b39e144322", 0xa740d1eaf6d63926}, // onnxruntime-common@1.24.0-dev.20251116-b39e144322
		{"dev.20260416-b7804b056c", 0xa20c877a59c393f9}, // onnxruntime-web@1.26.0-dev.20260416-b7804b056c
	} {
		if got := wyhash11([]byte(tc.input)); got != tc.want {
			t.Errorf("wyhash11(%q) = %016x, want %016x", tc.input, got, tc.want)
		}
	}
}

func TestCacheDirPrefixes(t *testing.T) {
	for _, tc := range []struct {
		base, version string
		want          string
	}{
		{"hono", "4.13.18", "hono@4.13.18@@"},
		{"url", "1.0.0-next.29", "url@1.0.0-1d148b7bc578d274@@"},
		{"x", "1.0.0+build", fmt.Sprintf("x@1.0.0+%016X@@", wyhash11([]byte("build")))},
	} {
		if got := cacheDirPrefixes(tc.base, tc.version); got[0] != tc.want {
			t.Errorf("cacheDirPrefixes(%q, %q) = %q, want %q first", tc.base, tc.version, got, tc.want)
		}
	}
}

// TestLockPackagesWebLock reads the full web pack lockfile for two hosts.
func TestLockPackagesWebLock(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(RepoRoot(t), "internal", "templates", "packs", "web", "files", "web", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	darwin := lockPackagesFor(data, "darwin", "arm64")
	linux := lockPackagesFor(data, "linux", "x64")
	for _, tc := range []struct {
		spec          string
		darwin, linux bool
	}{
		{"@polka/url@1.0.0-next.29", true, true},
		{"@emnapi/core@1.11.3", false, false},
		{"@tailwindcss/oxide-wasm32-wasi@4.3.3", false, false},
		{"@rolldown/binding-darwin-arm64@1.2.14", true, false},
		{"@rolldown/binding-linux-x64-gnu@1.2.14", false, true},
		{"@rolldown/binding-openharmony-arm64@1.2.14", false, false},
	} {
		if got := slices.Contains(darwin, tc.spec); got != tc.darwin {
			t.Errorf("darwin arm64 has %s = %v, want %v", tc.spec, got, tc.darwin)
		}
		if got := slices.Contains(linux, tc.spec); got != tc.linux {
			t.Errorf("linux x64 has %s = %v, want %v", tc.spec, got, tc.linux)
		}
	}
	if !slices.IsSorted(darwin) || len(darwin) < 100 {
		t.Errorf("lockPackagesFor darwin: %d specs, sorted=%v", len(darwin), slices.IsSorted(darwin))
	}
}

func containsEntry(env []string, want string) bool {
	for _, entry := range env {
		if entry == want {
			return true
		}
	}
	return false
}

// fakeTB records a failure instead of stopping the test.
type fakeTB struct {
	testing.TB
	failed  bool
	message string
}

func (f *fakeTB) Helper() {}

func (f *fakeTB) Fatalf(format string, args ...any) {
	f.failed = true
	f.message = fmt.Sprintf(format, args...)
}

func (f *fakeTB) Fatal(args ...any) {
	f.failed = true
	f.message = fmt.Sprint(args...)
}
