package cli

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newSecretCommand() *cobra.Command {
	return newGroupCommand("secret", "Manage the passwords, keys and tokens that apps use", newSecretCreateCommand(), newSecretListCommand())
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
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitSecretName(args[0])
			if err != nil {
				return err
			}
			if show && !generate {
				return usageError{errors.New("--show is only for a value that --generate makes. Nori never shows the others")}
			}
			wanted := api.NewSecret{Name: name, Generate: generate, Show: show}
			if !generate {
				if wanted.Value, err = readSecret(command, name); err != nil {
					return err
				}
			}
			created, err := c.CreateSecret(command.Context(), project, wanted)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("Created the secret %s in the project %s. Its apps use it as ${%s}.\n", created.Name, created.Project, created.Name)
			if show {
				text += fmt.Sprintf("Its value, shown only this once:\n\n  %s\n", created.Value)
			}
			return answer(command, created, text)
		}),
	}
	command.Flags().BoolVar(&generate, "generate", false, "make a value of 32 letters and digits, instead of asking for one")
	command.Flags().BoolVar(&show, "show", false, "print the value that --generate makes")
	return command
}

// readSecret asks for the value of a secret.
func readSecret(command *cobra.Command, name api.SecretName) (app.Hidden, error) {
	value, err := readExactly(command, fmt.Sprintf("Value of the secret %s: ", name), app.MaxSecret, withoutAddedLineBreak)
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
				rows = append(rows, []string{string(secret.Name), cmp.Or(appNames(secret.Apps), "-"), secret.ChangedAt.Format(time.RFC3339)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

// appNames lists the names of apps, for a person.
func appNames(apps []api.AppName) string {
	names := make([]string, 0, len(apps))
	for _, name := range apps {
		names = append(names, string(name))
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
