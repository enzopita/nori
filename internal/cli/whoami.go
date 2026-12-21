package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

func newWhoAmICommand() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show who you are signed in as, and with which permission",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			identity, err := c.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			return answer(command, identity,
				fmt.Sprintf("User:       %s\nPermission: %s\n", identity.User, identity.Permission))
		}),
	}
}
