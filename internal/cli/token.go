package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"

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
	var projects []string
	command := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an access token for a person or a tool",
		Long: `Create an access token for a person or a tool.

With --project, it covers only the projects that you name, and sees nothing of the
others. Without it, the access token covers the whole installation, also the
projects that you create later. Every access token sees the names and the state of
all machines. The rest that belongs to no project, such as to add or remove a
machine, access tokens and the audit log, needs admin over the whole installation.

A new project with the name of one that was removed is another project, which the
access token does not cover.

The permission read also shows the logs of the apps that the access token covers.
An app can write a secret to its own log, such as a password in an error. What a
health check prints counts as a log too, so it is in no error and not in the audit log.`,
		Example: "  nori token create assistant\n" +
			"  nori token create deploy-script --permission operate\n" +
			"  nori token create client --permission admin --project blog --project shop",
		Args: cobra.ExactArgs(1),
	}
	command.Flags().StringVar(&permission, "permission", "read", "what the access token allows: read, operate or admin")
	command.Flags().StringSliceVar(&projects, "project", nil, "cover only the project with this name. Repeat it to cover more")
	return changes(command, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string) (api.CreatedAccessToken, error) {
		scope := api.NewScope{Kind: api.ScopeInstallation}
		// An empty list, as from a variable of a script that has nothing, never
		// means the whole installation.
		if command.Flags().Changed("project") {
			scope = api.NewScope{Kind: api.ScopeProjects, Projects: make([]api.ProjectName, 0, len(projects))}
			for _, project := range projects {
				scope.Projects = append(scope.Projects, api.ProjectName(project))
			}
		}
		return with.CreateToken(command.Context(),
			api.NewAccessToken{Name: api.AccessTokenName(args[0]), Permission: api.Permission(permission), Scope: scope})
	}, showCreatedToken)
}

// showCreatedToken shows the only copy of a new access token.
func showCreatedToken(command *cobra.Command, c *client.Client, _ []string, created api.CreatedAccessToken) error {
	if created.Secret == "" {
		return fmt.Errorf("nobody has the access token %s: %w. Revoke it with nori token revoke %s, and create another", created.Name, errTokenLost, created.Name)
	}
	err := answer(command, created, fmt.Sprintf("The access token %s, with %s permission over %s, shown only this once:\n\n  %s\n",
		created.Name, created.Permission, scopeText(created.Scope), created.Secret))
	if err == nil {
		return nil
	}
	// Nobody has the access token, and it would still count as one that
	// can manage access. Stopping the command must not leave it either.
	revoking := c.Change(newRequestKey(), nil)
	if revokeErr := revoking.RevokeToken(context.WithoutCancel(command.Context()), string(created.Name)); revokeErr != nil {
		return fmt.Errorf("the access token %s could not be shown (%w), nor revoked afterwards: %w", created.Name, err, revokeErr)
	}
	return fmt.Errorf("the access token %s could not be shown, so it was revoked: %w", created.Name, err)
}

// scopeText says what an access token covers. No project can have a name with a
// space, so nobody takes a project for the whole installation.
func scopeText(scope api.Scope) string {
	if scope.Kind == api.ScopeInstallation {
		return "the whole installation"
	}
	if len(scope.Projects) == 0 {
		return "no project"
	}
	names := make([]string, 0, len(scope.Projects))
	for _, project := range scope.Projects {
		names = append(names, string(project.Name))
	}
	return strings.Join(names, ", ")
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
			rows := [][]string{{"NAME", "ID", "USER", "PERMISSION", "COVERS"}}
			for _, token := range list.AccessTokens {
				rows = append(rows, []string{
					string(token.Name), strconv.FormatInt(token.ID, 10), token.User, string(token.Permission), scopeText(token.Scope),
				})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newTokenRevokeCommand() *cobra.Command {
	return changes(&cobra.Command{
		Use:   "revoke <name>",
		Short: "Revoke an access token, which stops working at once",
		Args:  cobra.ExactArgs(1),
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string) (struct{}, error) {
		return struct{}{}, with.RevokeToken(command.Context(), args[0])
	}, func(command *cobra.Command, _ *client.Client, args []string, _ struct{}) error {
		return answer(command, struct {
			Name string `json:"name"`
		}{args[0]}, fmt.Sprintf("Revoked the access token %s.\n", args[0]))
	})
}
