package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newWhoAmICommand() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show who you are signed in as, and with which permission",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			c, err := signedInClient()
			if err != nil {
				return err
			}
			identity, err := c.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			return answer(command, identity,
				fmt.Sprintf("User:       %s\nPermission: %s\n", identity.User, identity.Permission))
		},
	}
}
