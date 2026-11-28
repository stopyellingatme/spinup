package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// guardCommand builds the command path (for example "generate resource") under a root
// command, so the guard sees the same parents as in the binary.
func guardCommand(path string) *cobra.Command {
	parent := &cobra.Command{Use: "spinup"}
	var c *cobra.Command
	for _, name := range strings.Fields(path) {
		c = &cobra.Command{Use: name}
		parent.AddCommand(c)
		parent = c
	}
	return c
}

// guardApp writes spinup.toml and, when packs is not nil, a spinup.lock with packs and
// answers. It returns an App that runs in that directory.
func guardApp(t *testing.T, packs []string, answers map[string]any) *App {
	t.Helper()
	return guardAppAt(t, "", packs, answers)
}

// guardAppAt is guardApp with the template version of the lock.
func guardAppAt(t *testing.T, version string, packs []string, answers map[string]any) *App {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "spinup.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if packs != nil {
		lock := manifest.New()
		lock.TemplateVersion = version
		lock.Packs = packs
		lock.Answers = answers
		if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
			t.Fatal(err)
		}
	}
	return &App{Flags: &GlobalFlags{Dir: root}, UI: ui.New(nil, nil, nil, ui.Options{})}
}

func TestLegacyGuard(t *testing.T) {
	t.Parallel()
	web := []string{"base", "api", "web"}
	apiOnly := []string{"base", "api"}
	for _, tc := range []struct {
		name    string
		command string
		packs   []string
		answers map[string]any
		blocked bool
	}{
		{"no lock", "generate resource", nil, nil, false},
		{"API-only lock with node", "generate resource", apiOnly, map[string]any{"frontend_mode": "node", "package_manager": "pnpm"}, false},
		{"web lock with node", "generate resource", web, map[string]any{"frontend_mode": "node"}, true},
		{"web lock with pnpm", "dev", web, map[string]any{"frontend_mode": "embed", "package_manager": "pnpm"}, true},
		{"web lock with embed and bun", "generate resource", web, map[string]any{"frontend_mode": "embed", "package_manager": "bun"}, false},
		{"web lock without the answers", "generate resource", web, map[string]any{}, false},
		{"module add", "module add", web, map[string]any{"frontend_mode": "node"}, true},
		{"skip new", "new", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip upgrade", "upgrade", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip upgrade subcommand", "upgrade apply", web, map[string]any{"package_manager": "pnpm"}, false},
		{"skip self-update", "self-update", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip version", "version", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip doctor", "doctor", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip docs", "docs", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip completion", "completion zsh", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip help", "help", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip module list", "module list", web, map[string]any{"frontend_mode": "node"}, false},
		{"skip shell completion", cobra.ShellCompRequestCmd, web, map[string]any{"frontend_mode": "node"}, false},
		{"skip shell completion without descriptions", cobra.ShellCompNoDescRequestCmd, web, map[string]any{"package_manager": "pnpm"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app := guardApp(t, tc.packs, tc.answers)
			err := legacyGuard(guardCommand(tc.command), app)
			if !tc.blocked {
				if err != nil {
					t.Fatalf("guard blocked %q: %v", tc.command, err)
				}
				return
			}
			var ue *ui.Error
			if !errors.As(err, &ue) {
				t.Fatalf("guard error = %v, want a *ui.Error", err)
			}
			want := "cannot run spinup " + tc.command + ": this app uses Node mode or pnpm, which spinup no longer supports"
			if ue.Error() != want || ue.Try != "run spinup upgrade, then follow docs/upgrade/remove-node.md" {
				t.Fatalf("guard error = %q, Try = %q", ue.Error(), ue.Try)
			}
		})
	}
}

// TestLegacyGuardOldLocks covers the locks with no answer frontend_mode or package_manager
// (review finding 14). Before alpha.302 a web app used Node mode and pnpm.
func TestLegacyGuardOldLocks(t *testing.T) {
	t.Parallel()
	web := []string{"base", "api", "web"}
	for _, tc := range []struct {
		name, version string
		packs         []string
		answers       map[string]any
		blocked       bool
	}{
		{"web lock before alpha.302", "0.1.0-alpha.250", web, map[string]any{"app_name": "demo"}, true},
		{"web lock before alpha.302 with bun only", "0.1.0-alpha.250", web, map[string]any{"package_manager": "bun"}, true},
		{"web lock before alpha.302 with embed only", "0.1.0-alpha.250", web, map[string]any{"frontend_mode": "embed"}, true},
		{"API-only lock before alpha.302", "0.1.0-alpha.250", []string{"base", "api"}, map[string]any{}, false},
		{"web lock at RemoveNodeSince with node", migrate.RemoveNodeSince, web, map[string]any{"frontend_mode": "node", "package_manager": "pnpm"}, false},
		{"web lock after alpha.302 without the answers", "0.1.0-alpha.900", web, map[string]any{}, false},
		{"dev web lock without the answers", "0.0.0-dev", web, map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := legacyGuard(guardCommand("generate resource"), guardAppAt(t, tc.version, tc.packs, tc.answers))
			var ue *ui.Error
			if blocked := errors.As(err, &ue); blocked != tc.blocked {
				t.Fatalf("guard error = %v, want blocked %v", err, tc.blocked)
			}
			if tc.blocked && ue.Try != "run spinup upgrade, then follow docs/upgrade/remove-node.md" {
				t.Fatalf("Try = %q", ue.Try)
			}
		})
	}
}

func TestLegacyGuardIgnoresBrokenLock(t *testing.T) {
	t.Parallel()
	app := guardApp(t, nil, nil)
	if err := os.WriteFile(filepath.Join(app.Flags.Dir, "spinup.lock"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := legacyGuard(guardCommand("generate resource"), app); err != nil {
		t.Fatalf("guard blocked a broken lock: %v", err)
	}
}

func TestLegacyGuardOutsideProject(t *testing.T) {
	t.Parallel()
	app := &App{Flags: &GlobalFlags{Dir: t.TempDir()}, UI: ui.New(nil, nil, nil, ui.Options{})}
	if err := legacyGuard(guardCommand("generate resource"), app); err != nil {
		t.Fatalf("guard blocked a directory with no project: %v", err)
	}
}
