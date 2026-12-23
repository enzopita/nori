package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newAppCommand() *cobra.Command {
	return newGroupCommand("app", "Manage apps", newAppCreateCommand(), newAppListCommand(), newAppShowCommand(), newAppLogsCommand(),
		newAppStartCommand(), newAppStopCommand(), newAppRestartCommand(), newAppRemoveCommand())
}

func newAppCreateCommand() *cobra.Command {
	var document app.Document
	var machine string
	var variables, volumes []string
	var following followFlags
	command := &cobra.Command{
		Use:   "create <project>/<app>",
		Short: "Create an app from an image, and wait until it is ready",
		Long: `Create an app from an image, and wait until it is ready, which is when it ran for
10 seconds in a row.

The name of the app is also the host name that the other apps of the project use
to reach it on the same machine.

If the app does not become ready, it stays stopped, and the command exits with 7.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app create blog/web --image nginx:1.29\n  nori app create blog/db --image ghcr.io/owner/db:2 --machine web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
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
			if document.Volumes, err = readVolumes(volumes); err != nil {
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
	command.Flags().StringVar(&machine, "machine", "", "name of the machine for the app (not needed if there is only one)")
	command.Flags().StringArrayVar(&volumes, "volume", nil, "keep a folder of the app in a volume of the project, as in data:/var/lib/data. Repeat it for more")
	following.addTo(command)
	return command
}

func newAppListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the apps of every machine that you can see, with their state",
		Long: `List the apps of every machine that you can see, with their state.

The state comes from each machine at this moment. It is unknown if the machine does
not answer. An app that ended by itself is restarting: the machine starts it again
after 1 second, then after about twice as long each time, up to 1 minute. The number
of times that it failed is forgotten once it ran for 10 minutes in a row.`,
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Apps(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "MACHINE", "STATE", "IMAGE"}}
			for i := range list.Apps {
				a := &list.Apps[i]
				rows = append(rows, []string{fullName(a.Project, a.Name), string(a.Machine), stateText(a), a.Document.Image})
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
				fullName(found.Project, found.Name), found.ID, found.Machine, stateText(&found), found.Document.Image, cmp.Or(found.Image, "-"), revision)
			return answer(command, found, text+shownVariables(found.Document.Variables))
		}),
	}
}

func newAppStartCommand() *cobra.Command {
	return newAppChangeCommand("start", "Start an app, and wait until it is ready", `Start an app, and wait until it is ready, which is when it ran for 10 seconds in a
row. From then on, it also starts with its machine.

An app that is running goes on as it is. One that is waiting for its next attempt
after it failed starts at once.

If the app does not become ready within 2 minutes, the command exits with 7, and the
machine goes on starting it. To end that, stop the app.
Ctrl+C stops only the watching: the operation goes on.`, (*client.Client).StartApp)
}

func newAppStopCommand() *cobra.Command {
	return newAppChangeCommand("stop", "Stop an app until someone starts it", `Stop an app until someone starts it. It stays stopped when its machine starts again.
Its configuration and its revision stay as they are.

Ctrl+C stops only the watching: the operation goes on.`, (*client.Client).StopApp)
}

func newAppRestartCommand() *cobra.Command {
	return newAppChangeCommand("restart", "Stop an app and start it again, and wait until it is ready", `Stop an app and start it again, and wait until it is ready. An app that was stopped
starts. It ends as nori app start does.

Ctrl+C stops only the watching: the operation goes on.`, (*client.Client).RestartApp)
}

func newAppRemoveCommand() *cobra.Command {
	var yes bool
	var following followFlags
	command := &cobra.Command{
		Use:   "remove <project>/<app>",
		Short: "Remove an app from its machine",
		Long: `Remove an app from its machine: its container, and what Nori created for it. Its
volumes stay with their data, and nori volume delete deletes them. The image stays on
the machine, and the containers that Nori did not create stay as they are. Another app
can then have the name.

It shows the app and asks first. If another app gets the name meanwhile, it removes
nothing, and asks again.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app remove blog/web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			started, err := removeApp(command, c, project, name, yes)
			if err != nil {
				return err
			}
			return following.follow(command, c, started)
		}),
	}
	command.Flags().BoolVar(&yes, "yes", false, "remove the app without asking")
	following.addTo(command)
	return command
}

// removeApp shows an app, and starts the operation that removes it if the person says
// so.
func removeApp(command *cobra.Command, c *client.Client, project, name string, yes bool) (api.Operation, error) {
	for {
		found, err := c.App(command.Context(), project, name)
		if err != nil {
			return api.Operation{}, err
		}
		if !yes {
			removes, err := confirm(command, fmt.Sprintf("This removes the app %s from %s, with its container:\n  ID:    %s\n  Image: %s\n  State: %s\nRemove it?",
				fullName(found.Project, found.Name), found.Machine, found.ID, found.Document.Image, stateText(&found)))
			if err != nil {
				return api.Operation{}, err
			}
			if !removes {
				return api.Operation{}, errNotConfirmed
			}
		}
		started, err := c.RemoveApp(command.Context(), project, name, found.ID)
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was removed: meanwhile, another app got the name.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return started, err
	}
}

// newAppChangeCommand returns a command that starts an operation on an app that
// exists.
func newAppChangeCommand(action, short, long string,
	start func(c *client.Client, ctx context.Context, project, name string) (api.Operation, error),
) *cobra.Command {
	var following followFlags
	command := &cobra.Command{
		Use:     action + " <project>/<app>",
		Short:   short,
		Long:    long,
		Example: "  nori app " + action + " blog/web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			started, err := start(c, command.Context(), project, name)
			if err != nil {
				return err
			}
			return following.follow(command, c, started)
		}),
	}
	following.addTo(command)
	return command
}

// stateText says what happens to an app, and how often it failed. An app that runs
// for a while and then ends, again and again, must not look as if it works.
func stateText(a *api.App) string {
	switch a.Failures {
	case 0:
		return string(a.State)
	case 1:
		return fmt.Sprintf("%s (failed once)", a.State)
	default:
		return fmt.Sprintf("%s (failed %d times)", a.State, a.Failures)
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
		if !utf8.ValidString(text) {
			return nil, api.InvalidField("body.document.variables."+name, app.ErrNotUnicode)
		}
		variables[name] = value
	}
	return variables, nil
}

// shownVariables is how a person reads the variables of an app, one in each line. A
// value that a line cannot show exactly is between quotes, as in Go.
func shownVariables(variables map[string]string) string {
	if len(variables) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Variables:\n")
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value := variables[name]
		if quoted := strconv.Quote(value); quoted != `"`+value+`"` || strings.TrimSpace(value) != value {
			value = quoted
		}
		fmt.Fprintf(&text, "  %s=%s\n", name, value)
	}
	return text.String()
}

// splitFullName splits the name of an app, such as blog/web, into the one of its
// project and its own.
func splitFullName(text string) (project, name string, err error) {
	return splitName(text, "the name of an app needs the one of its project before it, as in blog/web")
}

// splitName splits the full name of something that belongs to a project. If it is
// not one, the error is the hint.
func splitName(text, hint string) (project, name string, err error) {
	project, name, found := strings.Cut(text, "/")
	if !found || strings.Contains(name, "/") {
		return "", "", usageError{errors.New(hint)}
	}
	return project, name, nil
}

func fullName(project api.ProjectName, name api.AppName) string {
	return app.FullName(string(project), string(name))
}
