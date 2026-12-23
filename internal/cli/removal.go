package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newProjectRemoveCommand() *cobra.Command {
	var yes, deleteVolumes bool
	var following followFlags
	command := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a project with all that it has",
		Long: `Remove a project with all that it has, on every one of its machines. It shows
what that is, and asks first.

Nothing brings back the data of the volumes, so it asks about them apart. Where
nobody can be asked, a project with volumes needs --delete-volumes besides --yes.

All the machines of the project have to be online. If one of them does not end its
part, the project stays with what is left of it, and only removing it is possible:
run the same command again to go on.`,
		Example: "  nori project remove blog",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&yes, "yes", false, "remove the project without asking. A project with volumes needs --delete-volumes too")
	command.Flags().BoolVar(&deleteVolumes, "delete-volumes", false, "delete the volumes of the project, with all their data, without asking about them")
	following.addTo(command)
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.Operation, error) {
		return removeProject(command, c, with, args[0], yes, deleteVolumes)
	}, following.follow)
}

// removeProject shows what a project has, and starts the operation that removes it if
// the person says so. If the project is being removed already, that is the operation.
func removeProject(command *cobra.Command, c *client.Client, with *client.Change, name string, yes, deleteVolumes bool) (api.Operation, error) {
	for {
		found, err := c.ProjectContents(command.Context(), name)
		if err != nil {
			return api.Operation{}, err
		}
		if found.Removal != "" {
			report(command, "The project is being removed already")
			return c.Operation(command.Context(), string(found.Removal))
		}
		deletes := deleteVolumes
		online := !slices.ContainsFunc(found.Machines, func(m api.ContentMachine) bool { return !m.Online })
		if !yes && online { // otherwise the server refuses, and says why
			if deletes, err = confirmRemoval(command, name, found, deleteVolumes); err != nil {
				return api.Operation{}, err
			}
		}
		started, err := with.RemoveProject(command.Context(), name, found.Seen, deletes)
		refused, ok := errors.AsType[*api.Error](err)
		if ok && refused.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was removed: meanwhile, the project got or lost something.") //nolint:errcheck // the question that follows fails too
			continue
		}
		if ok && refused.Code == "volumes-not-confirmed" {
			refused.Detail += ". To delete them too, use --delete-volumes"
		}
		return started, err
	}
}

// confirmRemoval asks whether to remove a project, and then whether to delete its
// volumes, unless the person said so before. It reports whether they said that volumes are
// deleted, which nobody asked if the project has none. It returns errNotConfirmed if an
// answer is not yes.
func confirmRemoval(command *cobra.Command, name string, found api.ProjectContents, deleteVolumes bool) (deletesVolumes bool, err error) {
	apps := each(found.Apps, func(a api.ContentApp) string { return fmt.Sprintf("%s on %s", a.Name, a.Machine) })
	volumes := each(found.Volumes, func(v api.ContentVolume) string { return fmt.Sprintf("%s on %s", v.Name, v.Machine) })
	secrets := each(found.Secrets, func(s api.ContentSecret) string { return string(s.Name) })
	machines := each(found.Machines, func(m api.ContentMachine) string { return string(m.Name) })
	registries := each(found.Registries, func(r api.RegistryName) string { return string(r) })
	questions := []string{fmt.Sprintf("This removes the project %s with all that it has. Nothing brings it back.\n"+
		"  Machines:             %s\n  Apps:                 %s\n  Volumes:              %s\n  Secrets:              %s\n  Registry credentials: %s\nRemove it?",
		name, shownList(machines), shownList(apps), shownList(volumes), shownList(secrets), shownList(registries))}
	if len(volumes) > 0 && !deleteVolumes {
		questions = append(questions, fmt.Sprintf("Its volumes go with all their data: %s.\nDelete that data too?", shownList(volumes)))
	}
	for _, question := range questions {
		confirmed, err := confirm(command, question)
		if err != nil {
			return false, err
		}
		if !confirmed {
			return false, errNotConfirmed
		}
	}
	return deleteVolumes || len(volumes) > 0, nil
}

func shownList(texts []string) string { return cmp.Or(strings.Join(texts, ", "), "-") }

func each[T any](items []T, text func(T) string) []string {
	texts := make([]string, 0, len(items))
	for _, item := range items {
		texts = append(texts, text(item))
	}
	return texts
}

// machinesText names the machines of an operation that has parts, as in db and web.
func machinesText(o api.Operation) string { return namesOfMachines(o.Parts) }

func namesOfMachines(parts []api.OperationPart) string {
	return strings.Join(slices.Compact(each(parts, func(p api.OperationPart) string { return string(p.Machine) })), " and ") // the ones of one machine come together
}

// silenceText says which machines do not say how an operation goes.
func silenceText(o api.Operation) string {
	if len(o.Parts) == 0 {
		return fmt.Sprintf("the machine %s does not answer", o.Machine)
	}
	silent := slices.DeleteFunc(slices.Clone(o.Parts), func(p api.OperationPart) bool { return p.Result != api.OperationUnknown })
	names := namesOfMachines(silent)
	if len(silent) > 0 && names == string(silent[0].Machine) {
		return fmt.Sprintf("the machine %s does not answer", names)
	}
	return fmt.Sprintf("the machines %s do not answer", names)
}

// partsText says where an operation happens and which steps it began, for each machine if
// it has several.
func partsText(o api.Operation) (machines, steps string) {
	nameOf := func(s api.BegunStep) string { return string(s.Step) }
	if o.Machine != "" {
		return string(o.Machine), shownList(each(o.Steps, nameOf))
	}
	if app.Action(o.Action) == app.Import {
		return machinesText(o), stepsOfImport(o)
	}
	machines = shownList(each(o.Parts, func(p api.OperationPart) string { return fmt.Sprintf("%s (%s)", partName(p), p.Result) }))
	var all []string
	for i := range o.Parts {
		place := placeText(o.Parts[i])
		all = append(all, each(o.Parts[i].Steps, func(s api.BegunStep) string { return nameOf(s) + " " + place })...)
	}
	return machines, shownList(all)
}

// placeText says where a part of an operation happens, after what it does.
func placeText(part api.OperationPart) string {
	if part.App == "" {
		return "on " + string(part.Machine)
	}
	return "for " + partName(part)
}

// partStepText says to a person what a machine is doing in an operation that has parts.
func partStepText(o api.Operation, part *api.OperationPart, step api.OperationStep) string {
	if app.Action(o.Action) == app.Import {
		return stepOfImportText(o, part, step)
	}
	if part.App != "" {
		text := stepText(api.Operation{Machine: part.Machine}, step)
		if text == "" {
			return ""
		}
		return partName(*part) + ": " + text
	}
	switch step {
	case api.StepStopping:
		return "Removing the apps from " + string(part.Machine)
	case api.StepDeleting:
		return "Deleting the volumes on " + string(part.Machine)
	default:
		return ""
	}
}
