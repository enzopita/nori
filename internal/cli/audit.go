package cli

import (
	"cmp"
	"time"

	"github.com/spf13/cobra"
)

func newAuditCommand() *cobra.Command {
	return newGroupCommand("audit", "Read the audit log, which Nori never edits", newAuditListCommand())
}

func newAuditListCommand() *cobra.Command {
	var limit int
	command := &cobra.Command{
		Use:   "list",
		Short: "List who did what, and when, including what was denied",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			c, err := signedInClient()
			if err != nil {
				return err
			}
			log, err := c.AuditLog(command.Context(), limit)
			if err != nil {
				return err
			}
			rows := [][]string{{"TIME", "USER", "ACCESS TOKEN", "ACTION", "TARGET", "RESULT"}}
			for _, e := range log.Entries {
				rows = append(rows, []string{
					e.Time.UTC().Format(time.RFC3339),
					cmp.Or(e.User, "-"), cmp.Or(e.AccessTokenName, "-"), e.Action, cmp.Or(e.Target, "-"), e.Result,
				})
			}
			return answer(command, log, table(rows))
		},
	}
	command.Flags().IntVar(&limit, "limit", 100, "how many of the newest entries to list")
	return command
}
