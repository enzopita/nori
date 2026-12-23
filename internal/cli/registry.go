package cli

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newRegistryCommand() *cobra.Command {
	return newGroupCommand("registry", "Manage the credentials that a project uses to download private images",
		newRegistryAddCommand(), newRegistryListCommand(), newRegistryReplaceCommand(), newRegistryRemoveCommand())
}

func newRegistryAddCommand() *cobra.Command {
	var user string
	command := &cobra.Command{
		Use:   "add <project> <registry>",
		Short: "Give a project the credential of a registry",
		Long: `Give a project the credential of a registry, so that its apps can use the private
images there. No other project can use it, and no app can read it.

The registry is the first part of the names of its images, such as ghcr.io, or
docker.io for Docker Hub. nori asks for the password or the token of the user, or
reads it from standard input, and never shows it again. Use standard input for one
that has several lines, such as a key of Google Cloud.`,
		Example: "  nori registry add blog ghcr.io --user octocat\n  nori registry add blog docker.io --user octocat < token.txt",
		Args:    cobra.ExactArgs(2),
	}
	command.Flags().StringVar(&user, "user", "", "name of the user of the registry")
	_ = command.MarkFlagRequired("user") //nolint:errcheck // it fails only if there is no such flag
	return changesWith(command, func(command *cobra.Command, args []string) (app.Hidden, error) {
		registry := api.RegistryName(args[1])
		// Nobody has to type a password only to learn that the rest is wrong.
		if err := cmp.Or(
			api.InvalidField("path.project", api.ProjectName(args[0]).Check()),
			api.InvalidField("body.registry", registry.Check()),
			api.InvalidField("body.user", api.RegistryUser(user).Check()),
		); err != nil {
			return "", err
		}
		return readRegistryPassword(command, user, registry)
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string, password app.Hidden) (api.RegistryCredential, error) {
		return with.AddRegistryCredential(command.Context(), args[0], api.NewRegistryCredential{
			Registry: api.RegistryName(args[1]), User: api.RegistryUser(user), Password: password,
		})
	}, func(command *cobra.Command, _ *client.Client, args []string, added api.RegistryCredential) error {
		return answer(command, added, fmt.Sprintf("Added the credential of %s for %s to the project %s.\n", added.User, added.Registry, args[0]))
	})
}

// readRegistryPassword asks for the password of the user of a registry.
func readRegistryPassword(command *cobra.Command, user string, registry api.RegistryName) (app.Hidden, error) {
	question := fmt.Sprintf("Password or token for %s: ", registry)
	if user != "" {
		question = fmt.Sprintf("Password or token of %s for %s: ", user, registry)
	}
	password, err := readHidden(command, question, api.RegistryPasswordMaxLength)
	for _, refused := range []error{errNothingGiven, errTooLong, errNotText} {
		if errors.Is(err, refused) {
			return "", api.InvalidField("body.password", err)
		}
	}
	return password, err
}

func newRegistryListCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "list <project>",
		Short:   "List the registry credentials of a project, without their passwords",
		Example: "  nori registry list blog",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			list, err := c.RegistryCredentials(command.Context(), args[0])
			if err != nil {
				return err
			}
			rows := [][]string{{"REGISTRY", "USER"}}
			for _, credential := range list.RegistryCredentials {
				rows = append(rows, []string{string(credential.Registry), string(credential.User)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newRegistryReplaceCommand() *cobra.Command {
	var user string
	command := &cobra.Command{
		Use:   "replace <project> <registry>",
		Short: "Replace the credential of a project for a registry",
		Long: `Replace the credential of a project for a registry, such as when its password or
token expires. The apps that run go on as they are.

nori asks for the new password or token, or reads it from standard input, as nori
registry add does. The user stays, unless you give another one.`,
		Example: "  nori registry replace blog ghcr.io\n  nori registry replace blog ghcr.io --user hubot < token.txt",
		Args:    cobra.ExactArgs(2),
	}
	command.Flags().StringVar(&user, "user", "", "name of the user of the registry (the one before, if it is missing)")
	return changesWith(command, func(command *cobra.Command, args []string) (app.Hidden, error) {
		registry := api.RegistryName(args[1])
		if err := cmp.Or(
			api.InvalidField("path.project", api.ProjectName(args[0]).Check()),
			api.InvalidField("path.registry", registry.Check()),
		); err != nil {
			return "", err
		}
		if command.Flags().Changed("user") {
			// An empty name would otherwise keep the user that is there.
			if err := api.InvalidField("body.user", api.RegistryUser(user).Check()); err != nil {
				return "", err
			}
		}
		return readRegistryPassword(command, user, registry)
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string, password app.Hidden) (api.RegistryCredential, error) {
		return with.ReplaceRegistryCredential(command.Context(), args[0], args[1], api.RegistryCredentialReplacement{
			User: api.RegistryUser(user), Password: password,
		})
	}, func(command *cobra.Command, _ *client.Client, args []string, replaced api.RegistryCredential) error {
		return answer(command, replaced, fmt.Sprintf("Replaced the credential of the project %s for %s. It is now of %s.\n", args[0], replaced.Registry, replaced.User))
	})
}

func newRegistryRemoveCommand() *cobra.Command {
	return changes(&cobra.Command{
		Use:   "remove <project> <registry>",
		Short: "Delete the credential of a project for a registry",
		Long: `Delete the credential of a project for a registry. The apps that run go on, and
start again without it. Creating or changing one that uses a private image there
fails from then on.`,
		Example: "  nori registry remove blog ghcr.io",
		Args:    cobra.ExactArgs(2),
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string) (struct{}, error) {
		return struct{}{}, with.RemoveRegistryCredential(command.Context(), args[0], args[1])
	}, func(command *cobra.Command, _ *client.Client, args []string, _ struct{}) error {
		return answer(command, struct {
			Project  string `json:"project"`
			Registry string `json:"registry"`
		}{args[0], args[1]}, fmt.Sprintf("Removed the credential of the project %s for %s.\n", args[0], args[1]))
	})
}
