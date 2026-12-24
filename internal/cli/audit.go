package cli

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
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
		Long: `List who did what, and when, including what was denied.

When someone that the server does not accept keeps trying, the first attempt is
listed as any other. The ones that follow share one line per hour, which says how
many there were.

COVERS says what the access token covered at that moment: the installation, or
only some projects.

An action that starts an operation has two lines with the same operation: one when
it was accepted, and one with its result. If it gives an app more than others have,
TARGET says which protections it relaxes, and in which app if it is an import.`,
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			log, err := c.AuditLog(command.Context(), limit)
			if err != nil {
				return err
			}
			rows := [][]string{{"TIME", "USER", "ACCESS TOKEN", "TOKEN ID", "COVERS", "ACTION", "TARGET", "RESULT"}}
			for i := range log.Entries {
				e := &log.Entries[i]
				id, covers, target := "-", "-", cmp.Or(e.Target, "-")
				if e.AccessTokenID != 0 {
					id = strconv.FormatInt(e.AccessTokenID, 10)
				}
				if e.AccessTokenScope != nil {
					covers = scopeText(*e.AccessTokenScope)
				}
				if e.GrantedScope != nil {
					target += " (covers " + scopeText(*e.GrantedScope) + ")"
				}
				if e.Relaxed != nil {
					target += " (relaxes " + relaxedText(*e.Relaxed) + ")"
				}
				if e.Operation != "" {
					target += " (operation " + e.Operation + ")"
				}
				rows = append(rows, []string{
					e.Time.UTC().Format(time.RFC3339),
					cmp.Or(e.User, "-"), cmp.Or(e.AccessTokenName, "-"), id, covers, e.Action, target, resultOf(*e),
				})
			}
			return answer(command, log, table(rows))
		}),
	}
	command.Flags().IntVar(&limit, "limit", 100, "how many of the newest entries to list")
	return command
}

// relaxedText names the options with what they take away, and the apps of an import.
func relaxedText(r api.RelaxedByAction) string {
	if len(r.Apps) == 0 {
		return app.Relaxed(r.Relaxed).String()
	}
	var apps []string
	for _, name := range slices.Sorted(maps.Keys(r.Apps)) {
		apps = append(apps, app.Relaxed(r.Apps[name]).String()+" in "+name)
	}
	return strings.Join(apps, ", ")
}

// resultOf says how an action ended, and how often if it repeated. The server
// counts for an hour at most.
func resultOf(e api.AuditEntry) string {
	switch e.Repeats {
	case 0:
		return string(e.Result)
	case 1:
		return string(e.Result) + " 1 more time within an hour"
	default:
		return fmt.Sprintf("%s %d more times within an hour", e.Result, e.Repeats)
	}
}
