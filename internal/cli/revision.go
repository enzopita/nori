package cli

import (
	"errors"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newAppGoBackCommand() *cobra.Command {
	var following followFlags
	command := &cobra.Command{
		Use:   "go-back <project>/<app> <revision>",
		Short: "Make an app what it was in an older revision",
		Long: `Give an app the options and the exact version of the image that it had in an older
revision, and wait until it is ready. This makes a new revision, so you can come back
from it in the same way.

Going back restores the configuration and the image, never data. What a newer
version of the app wrote or converted stays as it is.

If the app does not become ready, it ends as nori app change does. If someone else
changes the app at the same time, nothing changes, and the command exits with 8.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app go-back blog/web 3",
		Args:    cobra.ExactArgs(2),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			to, err := readRevision(args[1])
			if err != nil {
				return err
			}
			found, err := c.App(command.Context(), project, name)
			if err != nil {
				return err
			}
			started, err := c.GoBack(command.Context(), project, name, api.BackToRevision{SeenApp: found.Seen(), BackTo: to})
			if err != nil {
				return err
			}
			return following.follow(command, c, started)
		}),
	}
	following.addTo(command)
	return command
}

// readRevision reads the number of a revision that a person wrote.
func readRevision(text string) (int64, error) {
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number < 1 {
		return 0, usageError{errors.New("a revision is a number from 1 on, as nori app show has it")}
	}
	return number, nil
}
