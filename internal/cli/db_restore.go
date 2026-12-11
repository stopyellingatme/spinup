package cli

import (
	"github.com/spf13/cobra"
	"github.com/stopyellingatme/spinup/internal/db/ops"
	exec "github.com/stopyellingatme/spinup/internal/exec"
)

func init() { registerDB(newDBRestore) }

func newDBRestore(app *App) *cobra.Command {
	var databaseURL string
	var allowProduction bool
	c := &cobra.Command{Use: "restore <file>", Example: `  # Load a dump into the development database
  spinup db restore backup.sql

  # Restore into an explicit database with local PostgreSQL tools
  spinup db restore copy.dump --database-url "$DESTINATION_DATABASE_URL" --yes --non-interactive`, Short: "Restore a dump into the development or explicit database", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		o := dbOptions(app, c, false)
		o.DatabaseURL, o.AllowProduction = databaseURL, allowProduction
		return ops.Restore(c.Context(), o, exec.OSRunner{}, args[0])
	}}
	c.Flags().StringVar(&databaseURL, "database-url", "", "select an explicit PostgreSQL URL with local client tools")
	c.Flags().BoolVar(&allowProduction, "allow-production", false, "allow a protected or non-local explicit database target")
	return c
}
