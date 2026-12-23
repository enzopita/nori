package cli

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newVolumeCommand() *cobra.Command {
	return newGroupCommand("volume", "Manage volumes, which keep the data of apps", newVolumeListCommand())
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
		if path.IsAbs(folder) {
			folder = path.Clean(folder) // as Docker does with /data/
		}
		volumes = append(volumes, app.UsedVolume{Name: name, Folder: folder})
	}
	return volumes, nil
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
