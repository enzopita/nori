package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
)

// An import has one part that downloads the images, and one for each app. These are the
// texts about them.

// partAsOperation is a part as if it was an operation of its own, for the texts about one
// app.
func partAsOperation(o api.Operation, part *api.OperationPart) api.Operation {
	return api.Operation{
		ID: part.ID, Action: part.Action, Project: o.Project, App: part.App, Machine: part.Machine, Ports: part.Ports,
		Volumes: part.Volumes, Revision: part.Revision, Result: part.Result, Reason: part.Reason, Steps: part.Steps, Gone: part.Gone,
	}
}

// partsOfApps are the parts of an import that create an app.
func partsOfApps(o api.Operation) []*api.OperationPart {
	var parts []*api.OperationPart
	for i := range o.Parts {
		if o.Parts[i].App != "" {
			parts = append(parts, &o.Parts[i])
		}
	}
	return parts
}

// createdProject reports whether the project of an import exists.
func createdProject(o api.Operation) bool {
	return slices.ContainsFunc(partsOfApps(o), func(part *api.OperationPart) bool { return part.Revision != 0 })
}

func stepOfImportText(o api.Operation, part *api.OperationPart, step api.OperationStep) string {
	text := stepText(partAsOperation(o, part), step)
	switch {
	case text == "":
		return ""
	case part.App == "":
		return "Downloading the images on " + string(part.Machine)
	default:
		return string(part.App) + ": " + strings.ToLower(text[:1]) + text[1:]
	}
}

func stepsOfImport(o api.Operation) string {
	var all []string
	for i := range o.Parts {
		for _, step := range o.Parts[i].Steps {
			all = append(all, strings.TrimSuffix(string(step.Step)+" "+string(o.Parts[i].App), " "))
		}
	}
	return shownList(all)
}

// stateOfPart says in a few words what became of the app of a part.
func stateOfPart(o api.Operation, part *api.OperationPart) string {
	one := partAsOperation(o, part)
	switch {
	case part.Result == api.OperationSucceeded && began(one, api.StepRunning):
		return "ended well"
	case part.Result == api.OperationSucceeded:
		return "running"
	case part.Result != api.OperationFailed && part.Result != api.OperationCancelled:
		return string(part.Result)
	case part.Revision == 0:
		return "not created"
	case began(one, api.StepRunning):
		return "did not end well"
	case ranApp(one):
		return "did not become ready"
	default:
		return "not started"
	}
}

func tableOfImport(o api.Operation) string {
	rows := [][]string{{"APP", "STATE", "IMAGE"}}
	for _, part := range partsOfApps(o) {
		rows = append(rows, []string{string(part.App), stateOfPart(o, part), cmp.Or(part.Image, "-")})
	}
	return table(rows)
}

// createdByImportText lists what an import created.
func createdByImportText(o api.Operation) string {
	var volumes strings.Builder
	shown := map[api.VolumeName]bool{} // because two apps can have the same one
	for _, part := range partsOfApps(o) {
		for _, volume := range part.Volumes {
			if !volume.Created || shown[volume.Name] || part.Revision == 0 {
				continue
			}
			shown[volume.Name] = true
			fmt.Fprintf(&volumes, "Created the volume %s for %s of %s", volume.Name, volume.Folder, part.App)
			if volume.FromImage {
				volumes.WriteString(", where the image keeps data")
			}
			volumes.WriteString("\n")
		}
	}
	return tableOfImport(o) + volumes.String()
}

func doneImportText(o api.Operation) string {
	var ports []api.OpenPort
	for i := range o.Parts {
		if !o.Parts[i].Gone {
			ports = append(ports, o.Parts[i].Ports...)
		}
	}
	machine := machinesText(o)
	return fmt.Sprintf("Created the project %s on %s\n", subject(o), machine) + createdByImportText(o) + howToOpen(api.MachineName(machine), ports)
}

// failedImport shows what an import left, and returns why it did not succeed.
func failedImport(command *cobra.Command, o api.Operation) error {
	text := []string{failedText(o)}
	if o.Result == api.OperationCancelled {
		text[0] += ": someone cancelled the import"
	}
	if o.Reason != "" {
		text[0] += ": " + o.Reason
	}
	if createdProject(o) {
		report(command, strings.TrimSuffix(createdByImportText(o), "\n"))
		for _, part := range partsOfApps(o) {
			if part.Result != api.OperationSucceeded && ranApp(partAsOperation(o, part)) && !part.Gone {
				text = append(text, fmt.Sprintf("To see what %s wrote: %s", part.App, logOfOperation(fullName(o.Project, part.App), part.ID)))
			}
		}
		if o.Gone {
			text = append(text, projectIsGone)
		} else {
			text = append(text, "To remove what was created: nori project remove "+subject(o))
		}
	}
	return operationError{api.Code(o.Result), o.ID, strings.Join(text, ". ")}
}
