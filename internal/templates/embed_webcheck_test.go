package templates_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

// The test needs the offline pnpm store, so it runs only for a unit that sets SPINUP_WEB_CHECK=1.
func TestEmbedWebCheck(t *testing.T) {
	if os.Getenv("SPINUP_WEB_CHECK") != "1" {
		t.Skip("set SPINUP_WEB_CHECK=1 to run the offline web check")
	}

	moduleList, set := os.LookupEnv("SPINUP_WEB_CHECK_MODULES")
	if !set {
		moduleList = "ci,auth"
	}
	modules := strings.Split(moduleList, ",")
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

	fsys := testutil.RenderPack(t, packs, embedAuthAnswers(strings.Join(modules, ","), false))
	checkEmbedRender(t, fsys)
	webDir := filepath.Join(t.TempDir(), "web")
	if err := fs.WalkDir(fsys, "web", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		dest := filepath.Join(webDir, filepath.FromSlash(strings.TrimPrefix(name, "web/")))
		if name == "web" {
			dest = webDir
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
		t.Fatalf("write web render: %v", err)
	}

	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	pnpm := filepath.Join(repo, "scripts", "bin", "pnpm")
	path := filepath.Join(repo, "scripts", "bin") + string(os.PathListSeparator) + "/opt/homebrew/opt/node@24/bin" + string(os.PathListSeparator) + os.Getenv("PATH")
	for _, args := range [][]string{{"install", "--frozen-lockfile", "--offline"}, {"run", "check"}, {"run", "test"}} {
		output := webCheckRun(t, webDir, pnpm, path, args)
		if args[1] == "check" && !regexp.MustCompile(`(?i)\b0 errors\b`).Match(output) {
			t.Fatalf("pnpm run check did not report 0 errors:\n%s", webCheckTail(output))
		}
	}
}

func webCheckRun(t *testing.T, dir, pnpm, path string, args []string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pnpm, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+path, "CI=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pnpm %s failed: %v\n%s", strings.Join(args, " "), err, webCheckTail(output))
	}
	return output
}

func webCheckTail(output []byte) string {
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return fmt.Sprint(strings.Join(lines, "\n"))
}
