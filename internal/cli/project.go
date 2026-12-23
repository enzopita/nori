package cli

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

func newProjectCommand() *cobra.Command {
	return newGroupCommand("project", "Manage projects", newProjectCreateCommand(), newProjectListCommand())
}

func newProjectCreateCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "create <name>",
		Short:   "Create a project, for apps that belong together",
		Example: "  nori project create blog",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			created, err := c.CreateProject(command.Context(), args[0])
			if err != nil {
				return err
			}
			return answer(command, created, fmt.Sprintf("Created the project %s.\n", created.Name))
		}),
	}
}

func newProjectListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the projects, with their apps and machines",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Projects(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "ID", "APPS", "MACHINES"}}
			for _, project := range list.Projects {
				machines := make([]string, 0, len(project.Machines))
				for _, machine := range project.Machines {
					machines = append(machines, string(machine))
				}
				rows = append(rows, []string{
					string(project.Name), strconv.FormatInt(project.ID, 10),
					cmp.Or(strings.Join(project.Apps, ", "), "-"), cmp.Or(strings.Join(machines, ", "), "-"),
				})
			}
			return answer(command, list, table(rows))
		}),
	}
}
