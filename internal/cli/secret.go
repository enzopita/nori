package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newSecretCommand() *cobra.Command {
	return newGroupCommand("secret", "Manage the passwords, keys and tokens that apps use",
		newSecretCreateCommand(), newSecretListCommand(), newSecretReplaceCommand(), newSecretDeleteCommand())
}

func newSecretCreateCommand() *cobra.Command {
	var generate, show bool
	command := &cobra.Command{
		Use:   "create <project>/<NAME>",
		Short: "Store a secret that the apps of a project can use",
		Long: `Store a secret that the apps of a project can use, such as a password, a key or a
token. The server encrypts it, and never shows it again.

nori asks for the value, or reads it from standard input. A value of one line loses
the line break at its end, which echo and most editors add. A value of several lines,
such as a private key, stays exactly as it is.

With --generate, the server makes a value of 32 letters and digits instead, and
nobody sees it. If a person or another program needs it too, --show prints it, only
this once.

It never changes a secret that exists.`,
		Example: "  nori secret create blog/DB_PASSWORD\n  nori secret create blog/TLS_KEY < key.pem\n  nori secret create blog/DB_PASSWORD --generate",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&generate, "generate", false, "make a value of 32 letters and digits, instead of asking for one")
	command.Flags().BoolVar(&show, "show", false, "print the value that --generate makes")
	return changesWith(command, func(command *cobra.Command, args []string) (app.Hidden, error) {
		_, name, err := splitSecretName(args[0])
		if err != nil {
			return "", err
		}
		if err := checkShow(show, generate); err != nil {
			return "", err
		}
		if generate {
			return "", nil
		}
		return readSecret(command, fmt.Sprintf("Value of the secret %s: ", name))
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string, value app.Hidden) (api.CreatedSecret, error) {
		project, name, err := splitSecretName(args[0])
		if err != nil {
			return api.CreatedSecret{}, err
		}
		return with.CreateSecret(command.Context(), project, api.NewSecret{Name: name, Value: value, Generate: generate, Show: show})
	}, func(command *cobra.Command, c *client.Client, _ []string, created api.CreatedSecret) error {
		return showCreatedSecret(command, c, created, show)
	})
}

// errSecretLost means that a value that was asked for was generated, and that nobody has
// it.
var errSecretLost = errors.New("the server shows it only once, and that answer was lost")

// showCreatedSecret says that a secret was created. If someone asked to see the value,
// this shows the only copy of it.
func showCreatedSecret(command *cobra.Command, c *client.Client, created api.CreatedSecret, show bool) error {
	text := fmt.Sprintf("Created the secret %s in the project %s. Its apps use it as ${%s}.\n", created.Name, created.Project, created.Name)
	if !show {
		return answer(command, created, text)
	}
	project := string(created.Project)
	if created.Value == "" {
		return fmt.Errorf("the secret %s was created, and nobody has its value: %w. Apps can use it as it is. For one that you can see, replace it: %s",
			created.Name, errSecretLost, replaceCommand(app.FullName(project, string(created.Name))))
	}
	err := answer(command, created, text+fmt.Sprintf("Its value, shown only this once:\n\n  %s\n", created.Value))
	if err == nil {
		return nil
	}
	// Nobody has the value, and the name would be taken. Stopping the command must
	// not leave it either.
	deleting := c.Change(newRequestKey(), nil)
	if deleteErr := deleting.DeleteSecret(context.WithoutCancel(command.Context()), project, created.Name, created.ID); deleteErr != nil {
		return fmt.Errorf("the secret %s could not be shown (%w), nor deleted afterwards: %w", created.Name, err, deleteErr)
	}
	return fmt.Errorf("the secret %s could not be shown, so it was deleted: %w", created.Name, err)
}

func checkShow(show, generate bool) error {
	if show && !generate {
		return usageError{errors.New("--show is only for a value that --generate makes. Nori never shows the others")}
	}
	return nil
}

// readSecret asks for the value of a secret.
func readSecret(command *cobra.Command, question string) (app.Hidden, error) {
	value, err := readExactly(command, question, app.MaxSecret, withoutAddedLineBreak)
	for _, refused := range []error{errNothingGiven, errTooLong, errNotText} {
		if errors.Is(err, refused) {
			return "", api.InvalidField("body.value", err)
		}
	}
	return value, err
}

// withoutAddedLineBreak takes out the line break at the end of a value of one line,
// where only a mistake puts one. A file of several lines, such as a key, needs it:
// OpenSSH refuses a private key without it.
func withoutAddedLineBreak(text string) string {
	line := withoutLineBreak(text)
	if strings.Contains(line, "\n") {
		return text
	}
	return line
}

func newSecretListCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "list <project>",
		Short:   "List the secrets of a project, without their values",
		Example: "  nori secret list blog",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			list, err := c.Secrets(command.Context(), args[0])
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "USED BY", "CHANGED"}}
			for _, secret := range list.Secrets {
				rows = append(rows, []string{string(secret.Name), cmp.Or(usersOf(secret), "-"), secret.ChangedAt.Format(time.RFC3339)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newSecretDeleteCommand() *cobra.Command {
	var yes bool
	command := &cobra.Command{
		Use:   "delete <project>/<NAME>",
		Short: "Delete a secret that no app uses",
		Long: `Delete a secret that no app uses. Nori cannot give its value back.

A new secret with the same name is another one. If another secret gets the name while
the command asks, it deletes nothing, and asks again.`,
		Example: "  nori secret delete blog/DB_PASSWORD",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&yes, "yes", false, "delete the secret without asking")
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (struct{}, error) {
		project, name, err := splitSecretName(args[0])
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, deleteSecret(command, c, with, project, name, yes)
	}, func(command *cobra.Command, _ *client.Client, args []string, _ struct{}) error {
		project, name, err := splitSecretName(args[0])
		if err != nil {
			return err
		}
		return answer(command, struct {
			Project string `json:"project"`
			Name    string `json:"name"`
		}{project, string(name)}, fmt.Sprintf("Deleted the secret %s of the project %s.\n", name, project))
	})
}

// deleteSecret deletes a secret that no app uses if the person says so.
func deleteSecret(command *cobra.Command, c *client.Client, with *client.Change, project string, name api.SecretName, yes bool) error {
	for {
		found, err := c.Secret(command.Context(), project, name)
		if err != nil {
			return err
		}
		if !yes {
			if err := found.CheckUnused(); err != nil {
				return err
			}
			deletes, err := confirm(command, fmt.Sprintf("This deletes the secret %s of the project %s, which no app uses. Nori cannot give its value back.\nDelete it?", name, project))
			if err != nil {
				return err
			}
			if !deletes {
				return errNotConfirmed
			}
		}
		err = with.DeleteSecret(command.Context(), project, name, found.ID)
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was deleted: meanwhile, another secret got the name.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return err
	}
}

// appNames lists the names of apps, for a person.
// usersOf names the apps that use a secret, and says which ones have the value from before.
func usersOf(secret api.Secret) string {
	names := make([]string, 0, len(secret.Apps))
	for _, name := range secret.Apps {
		shown := string(name)
		if slices.Contains(secret.Outdated, name) {
			shown += " (outdated)"
		}
		names = append(names, shown)
	}
	return strings.Join(names, ", ")
}

// splitSecretName splits the name of a secret, such as blog/DB_PASSWORD, into the one
// of its project and its own, and checks both: nobody has to type a value only to
// learn that the rest is wrong.
func splitSecretName(text string) (project string, name api.SecretName, err error) {
	project, rest, found := strings.Cut(text, "/")
	if !found {
		return "", "", usageError{errors.New("the name of a secret needs the one of its project before it, as in blog/DB_PASSWORD")}
	}
	name = api.SecretName(rest)
	if err := cmp.Or(
		api.InvalidField("path.project", api.ProjectName(project).Check()),
		api.InvalidField("body.name", name.Check()),
	); err != nil {
		return "", "", err
	}
	return project, name, nil
}
