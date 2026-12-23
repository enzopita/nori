package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newWhoAmICommand() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show who you are signed in as, with which permission, and over what",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			identity, err := c.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			return answer(command, struct {
				api.Identity
				Warning string `json:"warning,omitempty"`
			}{identity, sessionWarning()},
				fmt.Sprintf("User:       %s\nPermission: %s\nCovers:     %s\n", identity.User, identity.Permission, scopeText(identity.Scope)))
		}),
	}
}
