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
		RunE: func(command *cobra.Command, _ []string) error {
			s, err := loadSession()
			if err != nil {
				return err
			}
			server, err := client.New(s.Address, s.AccessToken)
			if err != nil {
				return err
			}
			identity, err := server.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "User:       %s\nPermission: %s\n", identity.User, identity.Permission)
			return err
		},
	}
}
