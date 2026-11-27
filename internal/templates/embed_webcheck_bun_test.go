package templates_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// TestEmbedWebCheckBun is the bun variant of TestEmbedWebCheck (ADR 0039 section 12.9). It
// renders a bun embed app and installs, checks, and tests the web app with no Node. It needs a
// warm bun cache, so it runs only for a unit that sets SPINUP_WEB_CHECK=1.
func TestEmbedWebCheckBun(t *testing.T) {
	if os.Getenv("SPINUP_WEB_CHECK") != "1" {
		t.Skip("set SPINUP_WEB_CHECK=1 to run the offline web check")
	}
	bun := testutil.RequireBun(t)

	moduleList, set := os.LookupEnv("SPINUP_WEB_CHECK_MODULES")
	if !set {
		moduleList = "ci,auth"
	}
	modules := strings.Split(moduleList, ",")
	packs := bunWebCheckPacks(t, modules)

	answers := embedAuthAnswers(strings.Join(modules, ","), false)
	answers["package_manager"] = "bun"
	answers["frontend_mode"] = "embed"
	fsys := testutil.RenderPack(t, packs, answers)
	checkEmbedRender(t, fsys)
	webDir := filepath.Join(t.TempDir(), "web")
	bunWebCheckWrite(t, fsys, webDir)

	cache := bunWebCheckCache(t, filepath.Join(webDir, "bun.lock"))
	noNode := testutil.NoNodeEnv(t, bun, append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache))
	for _, args := range [][]string{
		{"install", "--frozen-lockfile", "--offline"},
		{"--bun", "run", "check"},
		{"--bun", "run", "test"},
	} {
		output := bunWebCheckRun(t, webDir, bun, noNode.Env, args)
		if strings.Join(args, " ") == "--bun run check" && !regexp.MustCompile(`(?i)\b0 errors\b`).Match(output) {
			t.Fatalf("bun --bun run check did not report 0 errors:\n%s", webCheckTail(output))
		}
	}
	noNode.AssertNoNodeCalls(t)
}

// bunWebCheckPacks returns the packs of the render: the web stack plus each module pack.
func bunWebCheckPacks(t *testing.T, modules []string) []string {
	t.Helper()
	packs := []string{"base", "api", "web"}
	for _, module := range modules {
		if module == "" || !fs.ValidPath(module) || strings.Contains(module, "/") {
			t.Fatalf("invalid module %q: no matching pack\nTry: set SPINUP_WEB_CHECK_MODULES to a comma list of pack names", module)
		}
		if _, err := os.Stat(filepath.Join("packs", module, "pack.toml")); err != nil {
			t.Fatalf("module %q has no pack: %v\nTry: set SPINUP_WEB_CHECK_MODULES to a comma list of pack names", module, err)
		}
		packs = append(packs, module)
	}
	return packs
}

// bunWebCheckWrite writes the web directory of the render to webDir.
func bunWebCheckWrite(t *testing.T, fsys fs.FS, webDir string) {
	t.Helper()
	if err := fs.WalkDir(fsys, "web", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		dest := webDir
		if name != "web" {
			dest = filepath.Join(webDir, filepath.FromSlash(strings.TrimPrefix(name, "web/")))
		}
		if entry.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	}); err != nil {
		t.Fatalf("write the web render: %v\nTry: check the free disk space of the temporary directory", err)
	}
}

// bunWebCheckEntry matches one package line of bun.lock: the spec and the rest of the line.
var bunWebCheckEntry = regexp.MustCompile(`^\s+"[^"]+": \["([^"]+)"(.*)$`)

// bunWebCheckCache builds the private bun cache of the web check. testutil.WarmCache needs a
// cache entry for each line of the lockfile, but bun never caches three kinds of entries on
// this host: the binaries of another platform, the bundled entries, and the prerelease names
// (bun stores those under a hash). So the test passes WarmCache a lockfile without them and
// copies the prerelease entries by their version prefix.
func bunWebCheckCache(t *testing.T, lockfile string) string {
	t.Helper()
	data, err := os.ReadFile(lockfile)
	if err != nil {
		t.Fatal(err)
	}
	var kept, prerelease []string
	for _, line := range strings.SplitAfter(string(data), "\n") {
		match := bunWebCheckEntry.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if match == nil {
			kept = append(kept, line)
			continue
		}
		spec, rest := match[1], match[2]
		at := strings.LastIndex(spec, "@")
		version := spec[at+1:]
		switch {
		case at <= 0 || strings.ContainsAny(version, ":/"):
			kept = append(kept, line)
		case strings.Contains(rest, `"bundled": true`) || !bunWebCheckHost(rest):
		case strings.Contains(version, "-"):
			prerelease = append(prerelease, spec)
		default:
			kept = append(kept, line)
		}
	}
	filtered := filepath.Join(t.TempDir(), "bun.lock")
	if err := os.WriteFile(filtered, []byte(strings.Join(kept, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := testutil.WarmCache(t, filtered, filepath.Join(t.TempDir(), "bun-cache"))
	source := os.Getenv("BUN_INSTALL_CACHE_DIR")
	if source == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		source = filepath.Join(home, ".bun", "install", "cache")
	}
	for _, spec := range prerelease {
		at := strings.LastIndex(spec, "@")
		name, version := spec[:at], spec[at+1:]
		release, _, _ := strings.Cut(version, "-")
		from := filepath.Join(source, filepath.FromSlash(name))
		entries, _ := filepath.Glob(from + "@" + release + "-*@@*")
		if len(entries) == 0 {
			t.Fatalf("the bun cache %s has no entry for %s\nTry: run bun install once with the network in a directory that holds this bun.lock, then repeat the test", source, spec)
		}
		for _, entry := range entries {
			to := filepath.Join(cache, filepath.FromSlash(filepath.Dir(name)), filepath.Base(entry))
			if err := os.CopyFS(to, os.DirFS(entry)); err != nil {
				t.Fatalf("copy the bun cache entry %s: %v\nTry: check the free disk space of the temporary directory", spec, err)
			}
		}
	}
	return cache
}

// bunWebCheckHost reports whether the "os" and "cpu" fields of a lock entry allow this host.
func bunWebCheckHost(rest string) bool {
	hostOS := map[string]string{"windows": "win32"}[runtime.GOOS]
	if hostOS == "" {
		hostOS = runtime.GOOS
	}
	hostCPU := map[string]string{"amd64": "x64", "386": "ia32"}[runtime.GOARCH]
	if hostCPU == "" {
		hostCPU = runtime.GOARCH
	}
	for field, host := range map[string]string{"os": hostOS, "cpu": hostCPU} {
		value := regexp.MustCompile(`"` + field + `": ("[^"]*"|\[[^\]]*\])`).FindStringSubmatch(rest)
		if value == nil {
			continue
		}
		allowed, listed := false, false
		for _, item := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(value[1], -1) {
			if name, negated := strings.CutPrefix(item[1], "!"); negated {
				if name == host {
					return false
				}
				continue
			}
			listed = true
			allowed = allowed || item[1] == host
		}
		if listed && !allowed {
			return false
		}
	}
	return true
}

// bunWebCheckRun runs bun with args in dir under the no-node environment env and returns the
// combined output.
func bunWebCheckRun(t *testing.T, dir, bun string, env, args []string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	result, err := run.OSRunner{}.Run(ctx, run.Cmd{
		Name:       bun,
		Args:       args,
		Dir:        dir,
		Env:        append(slices.Clone(env), "CI=1"),
		ReplaceEnv: true,
	})
	output := append(append([]byte{}, result.Stdout...), result.Stderr...)
	if err != nil {
		t.Fatalf("bun %s failed: %v\n%s", strings.Join(args, " "), err, webCheckTail(output))
	}
	return output
}
