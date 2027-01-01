package cli

import (
	"errors"

	"github.com/spf13/cobra"
)

// resetCmd never removed anything, and said "Reset complete" (GitHub #1525,
// found at review). It stays so that a script that calls it fails with what to
// do instead; the former flags are accepted for the same reason.
var resetCmd = &cobra.Command{
	Use:    "reset",
	Short:  "Not available: says what to use instead",
	Hidden: true,
	RunE: func(*cobra.Command, []string) error {
		return errors.New("reset is not available and nothing was changed. " +
			"Stop a task with 'vornikctl task cancel'; remove a project and its data with " +
			"'vornikctl project archive' and then 'vornikctl project delete-now'")
	},
}

func init() {
	for _, name := range []string{"force", "keep-artifacts", "keep-db"} {
		resetCmd.Flags().Bool(name, false, "No effect")
	}
	rootCmd.AddCommand(resetCmd)
}
