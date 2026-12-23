package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newAppRevisionCommand() *cobra.Command {
	return newGroupCommand("revision", "See what an app was in each of its revisions",
		newAppRevisionListCommand(), newAppRevisionShowCommand(), newAppRevisionCompareCommand())
}

func newAppRevisionListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list <project>/<app>",
		Short: "List the revisions of an app: who made each one, when and how",
		Long: `List the revisions of an app: who made each one, when and how. The last one is the
current one. Nori keeps all of them until the app is removed.

READY says whether the app became ready with the revision. One that says "not tried"
is of an app that was stopped, and that nobody started with it yet. VERSION is the
exact version of the image.

A change that Nori undid makes no revision. It is in the audit log.`,
		Example: "  nori app revision list blog/web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			list, err := c.Revisions(command.Context(), project, name)
			if err != nil {
				return err
			}
			rows := [][]string{{"REVISION", "MADE", "USER", "ACCESS TOKEN", "ACTION", "READY", "VERSION"}}
			for i := range list.Revisions {
				r := &list.Revisions[i]
				rows = append(rows, []string{
					strconv.FormatInt(r.Number, 10), r.CreatedAt.UTC().Format(time.RFC3339), r.User, r.AccessTokenName,
					madeByText(r), readyText(r.Revision), r.Image,
				})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newAppRevisionShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "show <project>/<app> <revision>",
		Short:   "Show all that an app was in a revision",
		Example: "  nori app revision show blog/web 3",
		Args:    cobra.ExactArgs(2),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			number, err := readRevision(args[1])
			if err != nil {
				return err
			}
			r, err := c.Revision(command.Context(), project, name, number)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("Revision: %d\nMade:     %s\nUser:     %s\nToken:    %s\nAction:   %s\nReady:    %s\nImage:    %s\nVersion:  %s\n",
				r.Number, r.CreatedAt.UTC().Format(time.RFC3339), r.User, r.AccessTokenName, madeByText(&r.MadeRevision), readyText(r.Revision),
				r.Document.Image, r.Image)
			return answer(command, r, text+shownPortsOf(r.Document)+shownOptions(r.Document)+shownReadiness(r.Document)+shownDependencies(r.Document.Dependencies)+
				shownVariables(r.Document.Variables)+shownSecretFiles(r.Document.SecretFiles)+shownRevisionVolumes(r.Volumes))
		}),
	}
}

func newAppRevisionCompareCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "compare <project>/<app> <revision> [<revision>]",
		Short: "Show what is different between two revisions of an app",
		Long: `Show what is different between two revisions of an app. Without the second one, it
compares the first one with the current one.

A line with - is what the first one has, and a line with + is what the second one has
there. An option that only one of them has is in one line. The version is the exact one
of the image.`,
		Example: "  nori app revision compare blog/web 3\n  nori app revision compare blog/web 3 5",
		Args:    cobra.RangeArgs(2, 3),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			from, err := readRevision(args[1])
			if err != nil {
				return err
			}
			to, err := secondRevision(command, c, project, name, args[2:])
			if err != nil {
				return err
			}
			compared, err := c.CompareRevisions(command.Context(), project, name, from, to)
			if err != nil {
				return err
			}
			text := shownDifferences(compared.Differences)
			if text == "" {
				text = fmt.Sprintf("The revisions %d and %d of the app %s/%s have the same options, volumes and version of the image\n", from, to, project, name)
			}
			return answer(command, compared, text)
		}),
	}
}

// secondRevision returns the revision that a person wrote, or the current one of the app
// if there is none. While the app is being created, that is the first one, which the
// server does not find.
func secondRevision(command *cobra.Command, c *client.Client, project, name string, written []string) (int64, error) {
	if len(written) != 0 {
		return readRevision(written[0])
	}
	found, err := c.App(command.Context(), project, name)
	if err != nil {
		return 0, err
	}
	return max(found.Seen().Revision, 1), nil
}

// madeByText says what made a revision.
func madeByText(r *api.MadeRevision) string {
	if r.BackTo != 0 {
		return fmt.Sprintf("%s to %d", r.Action, r.BackTo)
	}
	return string(r.Action)
}

// shownPortsOf is how a person reads the ports that an app had.
func shownPortsOf(d app.Document) string {
	if len(d.Ports) == 0 {
		return ""
	}
	ports := make([]api.OpenPort, 0, len(d.Ports))
	for _, port := range d.Ports {
		ports = append(ports, api.OpenPort{Container: port.Container, Address: port.Address()})
	}
	return "Ports:    " + shownPorts(ports) + "\n"
}

// shownRevisionVolumes is how a person reads the volumes of a revision, each one as the
// option --volume writes it.
func shownRevisionVolumes(volumes []api.RevisionVolume) string {
	if len(volumes) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Volumes:\n")
	for _, v := range volumes {
		deleted := ""
		if v.Deleted {
			deleted = " (deleted since, so the app cannot go back to this revision)"
		}
		fmt.Fprintf(&text, "  %s%s\n", shownText(string(v.Name)+":"+v.Folder), deleted)
	}
	return text.String()
}

// readyText says whether an app became ready with a revision.
func readyText(r api.Revision) string {
	switch {
	case !r.Tried:
		return "not tried"
	case !r.Ready:
		return "no"
	default:
		return "yes"
	}
}

// shownDifferences is how a person reads what is different between two revisions. The
// names are the ones of nori app show: the exact version of the image is the version, and
// the image is what a person chose.
func shownDifferences(differences []api.Difference) string {
	const ofVolumes = "volumes." // before the folder
	showsVolumes := slices.ContainsFunc(differences, func(d api.Difference) bool { return strings.HasPrefix(d.Field, ofVolumes) })
	var text strings.Builder
	for _, d := range differences {
		if showsVolumes && d.Field == "document.volumes" {
			continue // each folder has its own line
		}
		if d.Field == "document.files" {
			text.WriteString(shownFileDifferences(filesIn(d.Before), filesIn(d.After)))
			continue
		}
		name, ofDocument := strings.CutPrefix(d.Field, "document.")
		folder, isVolume := strings.CutPrefix(d.Field, ofVolumes)
		switch {
		case isVolume:
			name = "volume in " + shownText(folder)
		case !ofDocument && d.Field == "image":
			name = "version"
		}
		for _, side := range []struct {
			mark  string
			value any
		}{{"-", d.Before}, {"+", d.After}} {
			if side.value == nil {
				continue
			}
			shown := valueText(side.value)
			if size, ok := side.value.(float64); ok && (name == "memory" || name == "shm_size") {
				shown = app.FormatSize(int64(size))
			}
			fmt.Fprintf(&text, "%s %s: %s\n", side.mark, name, shown)
		}
	}
	return text.String()
}

// filesIn returns the config files that a value of a revision has.
func filesIn(value any) []app.File {
	var files []app.File
	written, err := json.Marshal(value)
	if err != nil || json.Unmarshal(written, &files) != nil {
		return nil // no server of Nori says that
	}
	return files
}

// shownFileDifferences is how a person reads which config files are different. Their
// contents can be long, so it only says that one changed.
func shownFileDifferences(before, after []app.File) string {
	var text strings.Builder
	for _, file := range before {
		if !slices.Contains(after, file) {
			fmt.Fprintf(&text, "- files: %s\n", shownFile(file))
		}
	}
	for _, file := range after {
		if slices.Contains(before, file) {
			continue
		}
		changed := ""
		if slices.ContainsFunc(before, func(old app.File) bool { return old.Path == file.Path && old.Content != file.Content }) {
			changed = ", with another content"
		}
		fmt.Fprintf(&text, "+ files: %s%s\n", shownFile(file), changed)
	}
	return text.String()
}

// valueText is a value of a revision in one line.
func valueText(value any) string {
	if text, ok := value.(string); ok {
		return shownText(text)
	}
	if volume, ok := value.(map[string]any); ok && volume["name"] != nil {
		return shownText(fmt.Sprintf("%v (%v)", volume["name"], volume["id"])) // another one can have the name
	}
	written, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(written)
}

func newAppGoBackCommand() *cobra.Command {
	var seen seenFlag
	var following followFlags
	command := &cobra.Command{
		Use:   "go-back <project>/<app> <revision>",
		Short: "Make an app what it was in an older revision",
		Long: `Give an app the options, the volumes and the exact version of the image that it had in
an older revision, and wait until it is ready. This makes a new revision, so you can
come back from it in the same way.

Going back restores the configuration and image using current secret values. It never
restores data. What a newer version of the app wrote or converted stays as it is.

Nothing changes if one of the volumes or of the secrets was deleted, if something else
has one of the ports, or if the app cannot wait anymore for the apps that it depended on.

The machine still has the image of the revision before the current one, so going back
to that one does not need the registry. An older one can need it, and nothing changes
if the registry does not have the image anymore.

If the revision had a capability that other apps do not have, or
--gain-new-privileges, going back needs admin permission over the whole installation.

If the app does not become ready, it ends as nori app change does. If someone else
changes the app at the same time, nothing changes, and the command exits with 8.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app go-back blog/web 3",
		Args:    cobra.ExactArgs(2),
	}
	seen.addTo(command)
	following.addTo(command)
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.Operation, error) {
		project, name, err := splitFullName(args[0])
		if err != nil {
			return api.Operation{}, err
		}
		to, err := readRevision(args[1])
		if err != nil {
			return api.Operation{}, err
		}
		found, err := c.App(command.Context(), project, name)
		if err != nil {
			return api.Operation{}, err
		}
		if err := seen.check(found.Seen()); err != nil {
			return api.Operation{}, err
		}
		old, err := c.Revision(command.Context(), project, name, to)
		if err != nil {
			return api.Operation{}, err
		}
		warn(command, exposedSecretsWarning(old.Document))
		return with.GoBack(command.Context(), project, name, api.BackToRevision{SeenApp: found.Seen(), BackTo: to})
	}, following.follow)
}

// readRevision reads the number of a revision that a person wrote.
func readRevision(text string) (int64, error) {
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number < 1 {
		return 0, usageError{errors.New("a revision is a number from 1 on, as nori app revision list has it")}
	}
	return number, nil
}
