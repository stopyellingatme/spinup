package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/stopyellingatme/spinup/internal/backup"
)

func init() { registerBackup(newBackupDeletions) }

func newBackupDeletions(app *App) *cobra.Command {
	group := &cobra.Command{Use: "deletions", Example: "  spinup backup deletions pull --env production\n  spinup backup deletions push --env production", Short: "Copy the tenant delete list between this machine and the VM", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error {
		return fmt.Errorf("select delete list action: pull or push is missing\nTry: run spinup backup deletions pull --env <environment> or push --env <environment>")
	}}
	for _, action := range []string{"pull", "push"} {
		var file string
		c := &cobra.Command{Use: action, Example: "  spinup backup deletions " + action + " --env production\n  spinup backup deletions " + action + " --env production --file ./deletions.jsonl", Short: map[string]string{"pull": "Merge the VM delete list into the local copy", "push": "Append missing tenant IDs to the VM delete list"}[action], Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			o := backup.DeletionsOptions{Options: backupOptions(app, c), File: file}
			if action == "push" {
				return backup.PushDeletions(c.Context(), o)
			}
			return backup.PullDeletions(c.Context(), o)
		}}
		c.Flags().StringVar(&file, "file", "", "local copy (default ~/.config/spinup/deletions/<app>-<env>.jsonl)")
		group.AddCommand(c)
	}
	return group
}
