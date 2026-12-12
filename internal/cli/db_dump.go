package cli

import (
	"github.com/spf13/cobra"
	"github.com/stopyellingatme/spinup/internal/db/ops"
	exec "github.com/stopyellingatme/spinup/internal/exec"
)

func init() { registerDB(newDBDump) }

func newDBDump(app *App) *cobra.Command {
	var databaseURL string
	var allowProduction bool
	c := &cobra.Command{Use: "dump [file]", Example: `  # Dump the development database to the default file
  spinup db dump

  # Dump to a named file
  spinup db dump backup.sql

  # Dump an explicit database with local PostgreSQL tools
  spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL" --non-interactive`, Short: "Dump the development or explicit database (default " + ops.DefaultDumpFile + ")", Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		file := ""
		if len(args) > 0 {
			file = args[0]
		}
		o := dbOptions(app, c, false)
		o.DatabaseURL, o.AllowProduction = databaseURL, allowProduction
		return ops.Dump(c.Context(), o, exec.OSRunner{}, file)
	}}
	c.Flags().StringVar(&databaseURL, "database-url", "", "select an explicit PostgreSQL URL with local client tools")
	c.Flags().BoolVar(&allowProduction, "allow-production", false, "allow a protected or non-local explicit database target")
	return c
}
