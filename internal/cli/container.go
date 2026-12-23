package cli

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newContainerCommand() *cobra.Command {
	return newGroupCommand("container", "See the containers of the machines", newContainerListCommand())
}

func newContainerListCommand() *cobra.Command {
	var machine string
	command := &cobra.Command{
		Use:   "list",
		Short: "List the containers of every machine, including the stopped ones",
		Long: `List the containers of every machine, including the stopped ones.

Only the containers of the nori user of each machine are visible. Those of root
and of other users are not, because Nori runs without root.

An unmanaged container is one that Nori did not create. Nori shows it, and never
changes it. It belongs to no project, so an access token for some projects does
not see it.`,
		Example: "  nori container list\n  nori container list --machine web",
		Args:    cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			if command.Flags().Changed("machine") {
				// An empty name would otherwise ask for every machine.
				if err := api.InvalidField("query.machine", api.MachineName(machine).Check()); err != nil {
					return err
				}
			}
			list, err := c.Containers(command.Context(), machine)
			if err != nil {
				return err
			}
			warn(command, missingWarning(list.MissingMachines))
			rows := [][]string{{"MACHINE", "NAME", "IMAGE", "STATE", "AGE", "KIND"}}
			for _, container := range list.Containers {
				rows = append(rows, []string{
					string(container.Machine), container.Name, cmp.Or(container.Image, "-"), container.State,
					age(container.CreatedAt), container.Kind,
				})
			}
			return answer(command, list, table(rows))
		}),
	}
	command.Flags().StringVar(&machine, "machine", "", "list only the containers of the machine with this name")
	return command
}

// missingWarning is empty unless the list lacks the containers of a machine.
func missingWarning(machines []api.MachineName) string {
	if len(machines) == 0 {
		return ""
	}
	names := make([]string, 0, len(machines))
	for _, machine := range machines {
		names = append(names, string(machine))
	}
	return fmt.Sprintf("the list is missing the containers of %s: the server could not get them", strings.Join(names, ", "))
}

// age says how long ago something was created, in the largest unit that fits.
func age(createdAt time.Time) string {
	const day = 24 * time.Hour
	d := max(0, time.Since(createdAt)) // the clock of its machine can be ahead of this one
	switch {
	case d >= day:
		return fmt.Sprintf("%dd", d/day)
	case d >= time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm", d/time.Minute)
	default:
		return fmt.Sprintf("%ds", d/time.Second)
	}
}
