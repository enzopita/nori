package cli

import (
	"cmp"
	"errors"
	"fmt"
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
	var volumes []string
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
			return answer(command, found, fmt.Sprintf("Name:     %s\nID:       %s\nMachine:  %s\nState:    %s\nImage:    %s\nVersion:  %s\nRevision: %s\n",
				fullName(found.Project, found.Name), found.ID, found.Machine, found.State, found.Document.Image, cmp.Or(found.Image, "-"), revision))
		}),
	}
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
