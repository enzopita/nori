package cli

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newProjectCommand() *cobra.Command {
	return newGroupCommand("project", "Manage projects", newProjectCreateCommand(), newProjectListCommand(), newProjectShowCommand(), newProjectRemoveCommand())
}

func newProjectCreateCommand() *cobra.Command {
	return changes(&cobra.Command{
		Use:     "create <name>",
		Short:   "Create a project, for apps that belong together",
		Example: "  nori project create blog",
		Args:    cobra.ExactArgs(1),
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string) (api.Project, error) {
		return with.CreateProject(command.Context(), args[0])
	}, func(command *cobra.Command, _ *client.Client, _ []string, created api.Project) error {
		return answer(command, created, fmt.Sprintf("Created the project %s.\n", created.Name))
	})
}

func newProjectListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the projects that you can see, with their apps and machines",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Projects(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "ID", "STATE", "APPS", "MACHINES"}}
			for _, project := range list.Projects {
				apps, machines := contentsOf(project)
				rows = append(rows, []string{string(project.Name), project.ID, string(project.State), apps, machines})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newProjectShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "show <name>",
		Short:   "Show a project, with its apps and machines",
		Example: "  nori project show blog",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, err := c.Project(command.Context(), args[0])
			if err != nil {
				return err
			}
			apps, machines := contentsOf(project)
			return answer(command, project, fmt.Sprintf("Name:     %s\nID:       %s\nState:    %s\nApps:     %s\nMachines: %s\n", project.Name, project.ID, project.State, apps, machines))
		}),
	}
}

// contentsOf names the apps of a project, and the machines where it has some.
func contentsOf(project api.Project) (apps, machines string) {
	return cmp.Or(joinNames(project.Apps), "-"), cmp.Or(joinNames(project.Machines), "-")
}

func joinNames[T ~string](names []T) string {
	texts := make([]string, 0, len(names))
	for _, name := range names {
		texts = append(texts, string(name))
	}
	return strings.Join(texts, ", ")
}
