package cli

import (
	"cmp"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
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
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			log, err := c.AuditLog(command.Context(), limit)
			if err != nil {
				return err
			}
			rows := [][]string{{"TIME", "USER", "ACCESS TOKEN", "TOKEN ID", "ACTION", "TARGET", "RESULT"}}
			for _, e := range log.Entries {
				id := "-"
				if e.AccessTokenID != 0 {
					id = strconv.FormatInt(e.AccessTokenID, 10)
				}
				rows = append(rows, []string{
					e.Time.UTC().Format(time.RFC3339),
					cmp.Or(e.User, "-"), cmp.Or(e.AccessTokenName, "-"), id, e.Action, cmp.Or(e.Target, "-"), e.Result,
				})
			}
			return answer(command, log, table(rows))
		}),
	}
	command.Flags().IntVar(&limit, "limit", 100, "how many of the newest entries to list")
	return command
}
