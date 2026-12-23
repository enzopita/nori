package cli

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newVolumeCommand() *cobra.Command {
	return newGroupCommand("volume", "Manage volumes, which keep the data of apps", newVolumeListCommand(), newVolumeDeleteCommand())
}

func newVolumeListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the volumes that you can see, with their machine and the apps that use them",
		Long: `List the volumes that you can see, with their machine and the apps that use them.

A volume that no app uses stays until someone deletes it, and the list says which app
used it last.`,
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Volumes(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "MACHINE", "USED BY", "LAST USED BY"}}
			for _, v := range list.Volumes {
				rows = append(rows, []string{fullVolumeName(v), string(v.Machine), cmp.Or(joinNames(v.Apps), "-"), lastUseText(v)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newVolumeDeleteCommand() *cobra.Command {
	var yes bool
	var following followFlags
	command := &cobra.Command{
		Use:   "delete <project>/<volume>",
		Short: "Delete a volume with all its data",
		Long: `Delete a volume with all its data, which nothing brings back.

It shows the volume and asks first. It does not delete a volume that an app uses, also
if the app is stopped. If another volume gets the name meanwhile, it deletes nothing,
and asks again.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori volume delete blog/data",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitName(args[0], "the name of a volume needs the one of its project before it, as in blog/data")
			if err != nil {
				return err
			}
			started, err := deleteVolume(command, c, project, name, yes)
			if err != nil {
				return err
			}
			return following.follow(command, c, started)
		}),
	}
	command.Flags().BoolVar(&yes, "yes", false, "delete the volume without asking")
	following.addTo(command)
	return command
}

// deleteVolume shows a volume, and starts the operation that deletes it if the person
// says so.
func deleteVolume(command *cobra.Command, c *client.Client, project, name string, yes bool) (api.Operation, error) {
	for {
		found, err := c.Volume(command.Context(), project, name)
		if err != nil {
			return api.Operation{}, err
		}
		if !yes && len(found.Apps) == 0 { // otherwise the server refuses, and says why
			deletes, err := confirm(command, fmt.Sprintf("This deletes the volume %s from %s, with all its data. Nothing brings the data back.\n  ID:           %s\n  Last used by: %s\nDelete it?",
				fullVolumeName(found), found.Machine, found.ID, lastUseText(found)))
			if err != nil {
				return api.Operation{}, err
			}
			if !deletes {
				return api.Operation{}, errNotConfirmed
			}
		}
		started, err := c.DeleteVolume(command.Context(), project, name, found.ID)
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was deleted: meanwhile, another volume got the name.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return started, err
	}
}

// lastUseText says which app used a volume last, if none does now.
func lastUseText(v api.Volume) string {
	if v.LastUse == nil {
		return "-"
	}
	return fmt.Sprintf("%s, until %s", v.LastUse.App, v.LastUse.Until.UTC().Format(time.RFC3339))
}

// fullVolumeName is how a person writes the name of a volume, such as blog/data.
func fullVolumeName(v api.Volume) string { return string(v.Project) + "/" + string(v.Name) }

// readVolumes reads what a person gave to --volume, such as data:/var/lib/data. The
// server checks the rest, so that the reasons are the same everywhere.
func readVolumes(texts []string) ([]app.UsedVolume, error) {
	var volumes []app.UsedVolume
	for _, text := range texts {
		name, folder, found := strings.Cut(text, ":")
		if !found {
			return nil, usageError{errors.New("a volume needs its name and the folder of the app where it goes, as in data:/var/lib/data")}
		}
		volumes = append(volumes, app.UsedVolume{Name: name, Folder: cleanFolder(folder)})
	}
	return volumes, nil
}

// withVolumes adds volumes to the ones that an app has. One takes the place of the
// volume that the app has in the same folder.
func withVolumes(current, added []app.UsedVolume) []app.UsedVolume {
	for i, volume := range current {
		j := slices.IndexFunc(added, func(v app.UsedVolume) bool { return v.Folder == volume.Folder })
		if j >= 0 {
			current[i] = added[j]
			added = slices.Delete(added, j, j+1)
		}
	}
	return append(current, added...)
}

// withoutVolumes takes out the volumes that are in some folders of an app. The ones that
// Nori gave it because of its image are not in its document, so they stay.
func withoutVolumes(current []app.UsedVolume, folders []string) ([]app.UsedVolume, error) {
	for _, folder := range folders {
		i := slices.IndexFunc(current, func(v app.UsedVolume) bool { return v.Folder == cleanFolder(folder) })
		if i < 0 {
			return nil, usageError{fmt.Errorf("the app has no volume of its document in %q", folder)}
		}
		current = slices.Delete(current, i, i+1)
	}
	return current, nil
}

// cleanFolder writes a folder as Docker does with /data/.
func cleanFolder(folder string) string {
	if !path.IsAbs(folder) {
		return folder // the server says what is wrong with it
	}
	return path.Clean(folder)
}

// createdVolumesText says which volumes an operation created, one in each line. A
// person who did not mention one learns here that it exists.
func createdVolumesText(o api.Operation) string {
	var text strings.Builder
	for _, v := range o.Volumes {
		switch {
		case v.Created && v.FromImage:
			fmt.Fprintf(&text, "Created the volume %s for %s, where the image keeps data\n", v.Name, v.Folder)
		case v.Created:
			fmt.Fprintf(&text, "Created the volume %s for %s\n", v.Name, v.Folder)
		}
	}
	return text.String()
}
