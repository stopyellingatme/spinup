package cli

import (
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// legacyGuard stops a command in an app whose lock still selects Node mode or pnpm
// (ADR 0041 section 4.2). The commands that repair or inspect such an app pass: new,
// upgrade and its subcommands, self-update, version, doctor, docs, completion, help, the
// hidden shell completion commands, and module list. An app with no lock, an API-only app,
// an embed bun app, and a lock at or after migrate.RemoveNodeSince pass. A web lock before
// alpha.302 holds no answers, and it is a Node app (migrate.LegacyNodeLock).
func legacyGuard(c *cobra.Command, app *App) error {
	if legacyGuardSkipped(c) {
		return nil
	}
	if !migrate.LegacyNodeLock(legacyGuardLock(app.Flags.Dir)) {
		return nil
	}
	return &ui.Error{
		What: "cannot run " + c.CommandPath() + ": this app uses Node mode or pnpm, which spinup no longer supports",
		Try:  "run spinup upgrade, then follow docs/upgrade/remove-node.md",
	}
}

// legacyGuardSkipped reports whether c is a command that the legacy guard lets through.
func legacyGuardSkipped(c *cobra.Command) bool {
	if pinNoticeDisabled(c) {
		return true
	}
	// Cobra runs the root hooks for the shell completion requests too.
	if c.Name() == cobra.ShellCompRequestCmd || c.Name() == cobra.ShellCompNoDescRequestCmd {
		return true
	}
	return c.Name() == "list" && c.Parent() != nil && c.Parent().Name() == "module"
}

// legacyGuardLock loads the lock of the project that contains dir. It returns nil when no
// project or no readable lock exists: the command itself reports a missing or broken lock.
func legacyGuardLock(dir string) *manifest.Lock {
	if dir == "" {
		dir = "."
	}
	root, err := project.FindRoot(dir)
	if err != nil {
		return nil
	}
	lock, err := manifest.Load(filepath.Join(root, project.LockFile))
	if err != nil {
		return nil
	}
	return lock
}
