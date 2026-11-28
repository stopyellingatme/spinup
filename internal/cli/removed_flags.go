package cli

import (
	"github.com/spf13/cobra"

	"github.com/stopyellingatme/spinup/internal/ui"
)

// removedFlags maps the cobra error of each flag that ADR 0041 removed to its answer
// (ADR 0041 section 4.1). The flags came from the questions frontend_mode and
// package_manager, so cobra reports them as unknown flags. What holds the cause too, so the
// first line of the rendered error is the text of the ADR.
var removedFlags = map[string]*ui.Error{
	"unknown flag: --frontend-mode": {
		What: "cannot use --frontend-mode: spinup supports only the embed mode, where the Go binary serves the web app",
		Try:  "remove --frontend-mode, or read docs/upgrade/remove-node.md",
		Code: ui.ExitUsage,
	},
	"unknown flag: --package-manager": {
		What: "cannot use --package-manager: spinup uses bun for the web app",
		Try:  "remove --package-manager, or read docs/upgrade/remove-node.md",
		Code: ui.ExitUsage,
	},
}

// removedFlagError returns the error for a flag that ADR 0041 removed. It returns nil for
// any other error.
func removedFlagError(err error) error {
	if err == nil {
		return nil
	}
	answer, ok := removedFlags[err.Error()]
	if !ok {
		return nil
	}
	cp := *answer
	cp.Err = err
	return &cp
}

// withRemovedFlags returns a flag error function that answers the removed flags and passes
// every other error to prev.
func withRemovedFlags(prev func(*cobra.Command, error) error) func(*cobra.Command, error) error {
	return func(cmd *cobra.Command, err error) error {
		if removed := removedFlagError(err); removed != nil {
			return removed
		}
		return prev(cmd, err)
	}
}
