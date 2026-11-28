package templates_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	run "github.com/stopyellingatme/spinup/internal/exec"
	"github.com/stopyellingatme/spinup/internal/testutil"
)

// TestEmbedWebCheckBun renders a web app (ADR 0039 section 12.9) and installs, checks, and tests
// it with bun and no Node. It needs a warm bun cache, so it runs only for a unit that sets
// SPINUP_WEB_CHECK=1.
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

	fsys := testutil.RenderPack(t, packs, webAppAnswers(strings.Join(modules, ",")))
	checkEmbedRender(t, fsys)
	webDir := filepath.Join(t.TempDir(), "web")
	bunWebCheckWrite(t, fsys, webDir)

	cache := testutil.WarmCache(t, filepath.Join(webDir, "bun.lock"), filepath.Join(t.TempDir(), "bun-cache"))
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

// webCheckTail returns the last 40 lines of a tool output.
func webCheckTail(output []byte) string {
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}
