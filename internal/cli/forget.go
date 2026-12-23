package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newMachineForgetCommand() *cobra.Command {
	var yes bool
	command := &cobra.Command{
		Use:   "forget <name>",
		Short: "Forget a machine that does not come back, with what it has",
		Long: `Forget a machine that does not come back, with the apps and the volumes that it
has. It works while the machine is offline. It shows what Nori will not manage
anymore, and asks first.

The machine loses access at once. Its apps and volumes leave their projects, which
can then be changed and removed without it, but nothing is deleted on the machine:
its containers go on running. Whatever it did not finish ends as abandoned.

If the machine joins again, with nori machine add, it is a new one, and
nori container list shows what it still has as unmanaged.`,
		Example: "  nori machine forget web",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&yes, "yes", false, "forget the machine without asking")
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.ForgottenMachine, error) {
		return forgetMachine(command, c, with, args[0], yes)
	}, func(command *cobra.Command, _ *client.Client, _ []string, forgotten api.ForgottenMachine) error {
		return answer(command, forgotten, fmt.Sprintf("Forgot the machine %s. Its containers go on running, but Nori does not manage what it has anymore:\n%s",
			forgotten.Name, machineContentsText(forgotten.Apps, forgotten.Volumes, forgotten.Operations)))
	})
}

// forgetMachine shows what projects have on a machine, and forgets it if the person says
// so.
func forgetMachine(command *cobra.Command, c *client.Client, with *client.Change, name string, yes bool) (api.ForgottenMachine, error) {
	for {
		found, err := c.MachineContents(command.Context(), name)
		if err != nil {
			return api.ForgottenMachine{}, err
		}
		if !yes {
			confirmed, err := confirm(command, forgettingText(name, found)+"\nForget it?")
			if err != nil {
				return api.ForgottenMachine{}, err
			}
			if !confirmed {
				return api.ForgottenMachine{}, errNotConfirmed
			}
		}
		forgotten, err := with.ForgetMachine(command.Context(), name, found.Seen)
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was forgotten: meanwhile, the machine got or lost something.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return forgotten, err
	}
}

// forgettingText says what happens when a machine is forgotten.
func forgettingText(name string, found api.MachineContents) string {
	text := fmt.Sprintf("Nori will not manage what the machine %s has anymore:\n%s"+
		"Warning: its containers go on running, and nothing is deleted there. If the machine joins again, it is a new one.",
		name, machineContentsText(found.Apps, found.Volumes, found.Operations))
	if len(found.Operations) > 0 {
		text += "\nIts operations end as abandoned, because nobody will know what they did there."
	}
	if found.Online {
		text += "\nThe machine is online, so you can also remove what it has, and then the machine with nori machine remove."
	}
	return text
}

func machineContentsText(apps []api.MachineApp, volumes []api.MachineVolume, operations []api.OperationID) string {
	return fmt.Sprintf("  Apps:       %s\n  Volumes:    %s\n  Operations: %s\n",
		shownList(each(apps, func(of api.MachineApp) string { return app.FullName(string(of.Project), string(of.Name)) })),
		shownList(each(volumes, func(v api.MachineVolume) string { return app.FullName(string(v.Project), string(v.Name)) })),
		shownList(each(operations, func(id api.OperationID) string { return string(id) })))
}
