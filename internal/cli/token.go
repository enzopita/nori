package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/access"
)

func newTokenCommand() *cobra.Command {
	return newGroupCommand("token", "Manage access tokens",
		newTokenCreateCommand(), newTokenListCommand(), newTokenRevokeCommand())
}

func newTokenRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <name>",
		Short: "Revoke an access token, which stops working at once",
		Args:  cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			c, err := signedInClient()
			if err != nil {
				return err
			}
			if err := c.RevokeToken(command.Context(), args[0]); err != nil {
				return err
			}
			return answer(command, struct {
				Name string `json:"name"`
			}{args[0]}, fmt.Sprintf("Revoked the access token %s.\n", args[0]))
		},
	}
}

func newTokenListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the access tokens, without the tokens themselves",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			c, err := signedInClient()
			if err != nil {
				return err
			}
			list, err := c.Tokens(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "USER", "PERMISSION"}}
			for _, token := range list.AccessTokens {
				rows = append(rows, []string{token.Name, token.User, string(token.Permission)})
			}
			return answer(command, list, table(rows))
		},
	}
}

func newTokenCreateCommand() *cobra.Command {
	var permission string
	command := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an access token for a person or a tool",
		Example: "  nori token create assistant\n" +
			"  nori token create deploy-script --permission operate",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			c, err := signedInClient()
			if err != nil {
				return err
			}
			created, err := c.CreateToken(command.Context(), args[0], access.Permission(permission))
			if err != nil {
				return err
			}
			return answer(command, created, fmt.Sprintf("The access token %s, with %s permission, shown only this once:\n\n  %s\n",
				created.Name, created.Permission, created.AccessToken))
		},
	}
	command.Flags().StringVar(&permission, "permission", string(access.PermissionRead), "what the access token allows: read, operate or admin")
	return command
}
