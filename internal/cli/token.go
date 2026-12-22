package cli

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newTokenCommand() *cobra.Command {
	return newGroupCommand("token", "Manage access tokens",
		newTokenCreateCommand(), newTokenListCommand(), newTokenRevokeCommand())
}

func newTokenCreateCommand() *cobra.Command {
	var permission string
	command := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an access token for a person or a tool",
		Example: "  nori token create assistant\n" +
			"  nori token create deploy-script --permission operate",
		Args: cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			created, err := c.CreateToken(command.Context(), args[0], api.Permission(permission))
			if err != nil {
				return err
			}
			err = answer(command, created, fmt.Sprintf("The access token %s, with %s permission, shown only this once:\n\n  %s\n",
				created.Name, created.Permission, created.Secret))
			if err == nil {
				return nil
			}
			// Nobody has the access token, and it would still count as one that
			// can manage access. Stopping the command must not leave it either.
			if revokeErr := c.RevokeToken(context.WithoutCancel(command.Context()), string(created.Name)); revokeErr != nil {
				return fmt.Errorf("the access token %s could not be shown (%w), nor revoked afterwards: %w", created.Name, err, revokeErr)
			}
			return fmt.Errorf("the access token %s could not be shown, so it was revoked: %w", created.Name, err)
		}),
	}
	command.Flags().StringVar(&permission, "permission", "read", "what the access token allows: read, operate or admin")
	return command
}

func newTokenListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the access tokens, without the tokens themselves",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Tokens(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "ID", "USER", "PERMISSION"}}
			for _, token := range list.AccessTokens {
				rows = append(rows, []string{string(token.Name), strconv.FormatInt(token.ID, 10), token.User, string(token.Permission)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newTokenRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <name>",
		Short: "Revoke an access token, which stops working at once",
		Args:  cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			if err := c.RevokeToken(command.Context(), args[0]); err != nil {
				return err
			}
			return answer(command, struct {
				Name string `json:"name"`
			}{args[0]}, fmt.Sprintf("Revoked the access token %s.\n", args[0]))
		}),
	}
}
