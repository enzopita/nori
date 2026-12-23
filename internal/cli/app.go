package cli

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newAppCommand() *cobra.Command {
	return newGroupCommand("app", "Manage apps", newAppCreateCommand(), newAppListCommand(), newAppShowCommand())
}

func newAppCreateCommand() *cobra.Command {
	var document app.Document
	var machine string
	var variables []string
	var following followFlags
	var options optionFlags
	command := &cobra.Command{
		Use:   "create <project>/<app> [-- <command>...]",
		Short: "Create an app from an image, and wait until it is ready",
		Long: `Create an app from an image, and wait until it is ready, which is when it ran for
10 seconds in a row.

What follows -- is the command of the app, with one argument in each word, and
no shell reads it. With nothing after it, the app does not even have the command
of the image.

The name of the app is also the host name that the other apps of the project use
to reach it on the same machine.

If the app does not become ready, it stays stopped, and the command exits with 7.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app create blog/web --image nginx:1.29\n  nori app create blog/db --image ghcr.io/owner/db:2 --machine web",
		Args:    nameAndCommand,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			if err := options.apply(command, args[1:], &document); err != nil {
				return err
			}
			if command.Flags().Changed("machine") {
				// An empty name would otherwise ask the server to choose.
				if err := api.InvalidField("body.machine", api.MachineName(machine).Check()); err != nil {
					return err
				}
			}
			if document.Variables, err = readVariables(variables); err != nil {
				return err
			}
			// The server refuses the same, but only after it received everything, in JSON,
			// which cannot say a text that is not Unicode.
			if err := api.InvalidDocument(document.Check()); err != nil {
				return err
			}
			started, err := c.CreateApp(command.Context(), project, api.NewApp{
				Name: api.AppName(name), Machine: api.MachineName(machine), Document: document,
			})
			if err != nil {
				return err
			}
			return following.follow(command, c, started)
		}),
	}
	command.Flags().StringVar(&document.Image, "image", "", "image of the app, such as nginx:1.29")
	_ = command.MarkFlagRequired("image") //nolint:errcheck // it fails only if there is no such flag
	command.Flags().StringArrayVarP(&variables, "variable", "e", nil, "variable that the app receives, as NAME=value (repeat it for each one)")
	options.addTo(command)
	command.Flags().StringVar(&machine, "machine", "", "name of the machine for the app (not needed if there is only one)")
	following.addTo(command)
	return command
}

func newAppListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the apps of every machine that you can see, with their state",
		Long: `List the apps of every machine that you can see, with their state.

The state comes from each machine at this moment. It is unknown if the machine does
not answer. An app that nobody stopped, and that ended, is failed.`,
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Apps(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "MACHINE", "STATE", "IMAGE"}}
			for i := range list.Apps {
				a := &list.Apps[i]
				rows = append(rows, []string{fullName(a.Project, a.Name), string(a.Machine), string(a.State), a.Document.Image})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newAppShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "show <project>/<app>",
		Short:   "Show an app, with its state and the exact version of its image",
		Example: "  nori app show blog/web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			found, err := c.App(command.Context(), project, name)
			if err != nil {
				return err
			}
			revision := "-"
			if found.Revision != nil {
				revision = fmt.Sprint(found.Revision.Number)
				if !found.Revision.Ready {
					revision += " (not ready)"
				}
			}
			text := fmt.Sprintf("Name:     %s\nID:       %s\nMachine:  %s\nState:    %s\nImage:    %s\nVersion:  %s\nRevision: %s\n",
				fullName(found.Project, found.Name), found.ID, found.Machine, found.State, found.Document.Image, cmp.Or(found.Image, "-"), revision)
			return answer(command, found, text+shownOptions(found.Document)+shownVariables(found.Document.Variables))
		}),
	}
}

// readVariables reads the variables of a command, each one as NAME=value. A mistake
// names a variable only if it has a name, because the text can be a password.
func readVariables(texts []string) (map[string]string, error) {
	variables := make(map[string]string, len(texts))
	for _, text := range texts {
		name, value, found := strings.Cut(text, "=")
		if !found {
			return nil, usageError{errors.New("a variable needs its name and its value, as in --variable NAME=value")}
		}
		if _, repeated := variables[name]; repeated {
			return nil, usageError{fmt.Errorf("the variable %q is there twice, and an app can have only one with each name", name)}
		}
		variables[name] = value
	}
	return variables, nil
}

// shownVariables is how a person reads the variables of an app, one in each line.
func shownVariables(variables map[string]string) string {
	if len(variables) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Variables:\n")
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		fmt.Fprintf(&text, "  %s=%s\n", name, shownText(variables[name]))
	}
	return text.String()
}

// shownText is how a person reads a text that an app has. One that a line cannot show
// exactly is between quotes, as in Go.
func shownText(text string) string {
	if quoted := strconv.Quote(text); quoted != `"`+text+`"` || strings.TrimSpace(text) != text {
		return quoted
	}
	return text
}

// splitFullName splits the name of an app, such as blog/web, into the one of its
// project and its own.
func splitFullName(text string) (project, name string, err error) {
	project, name, found := strings.Cut(text, "/")
	if !found || strings.Contains(name, "/") {
		return "", "", usageError{errors.New("the name of an app needs the one of its project before it, as in blog/web")}
	}
	return project, name, nil
}

func fullName(project api.ProjectName, name api.AppName) string {
	return app.FullName(string(project), string(name))
}
