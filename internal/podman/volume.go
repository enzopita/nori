package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// volumeName is what Podman calls a volume. As with an app, the ID makes sure that
// nothing has the name by accident.
func volumeName(id string) string { return "nori-volume-" + id }

// creatingVolumes is held from the check that the machine does not have a volume until it
// does, because the apps of an import can share a new one, and because Podman makes the
// folder of a volume before it lists it.
var creatingVolumes sync.Mutex

// createVolumes creates the new volumes of an order on the machine. What an attempt
// before left of the same revision is not in the way, and the app gets it. It fails if the machine does not have
// one of the others: Podman would create an empty one in its place each time that the
// app starts, and it would look as if the data was lost.
func createVolumes(ctx context.Context, order app.Order, mounts []app.Mount) error {
	if len(mounts) == 0 {
		return nil
	}
	creatingVolumes.Lock()
	defer creatingVolumes.Unlock()
	kept, err := volumes(ctx)
	if err != nil {
		return err
	}
	project := order.App.Project
	created := map[string]bool{} // by ID, because an app can have the same one twice
	for _, mount := range mounts {
		name, creator := volumeName(mount.Volume), madeRevision(order)
		if mount.Shared {
			creator = order.Import
		}
		i := slices.IndexFunc(kept, func(t thing) bool { return t.name == name })
		found := i >= 0
		switch {
		case found && !mount.New && hasLostLabels(kept[i]):
			return lostVolumesError{[]string{name}}
		case found && (kept[i].labels[projectLabel] != project.ID || mount.New && kept[i].labels[operationLabel] != creator):
			return fmt.Errorf("the machine has %s, which Nori did not create for this app", kept[i])
		case found || created[mount.Volume]:
			continue
		case !mount.New:
			return whyMissing(ctx, name, mount.Folder)
		}
		if err := createVolume(ctx, project, creator, name); err != nil {
			return err
		}
		created[mount.Volume] = true
	}
	return nil
}

func createVolume(ctx context.Context, project app.Project, creator, name string) error {
	err := act(ctx, nil, "volume", "create", "--label", projectLabel+"="+project.ID,
		"--label", rangeLabel+"="+strconv.Itoa(project.IDRange), "--label", operationLabel+"="+creator, name)
	return err
}

// whyMissing says why an app cannot have a volume that Podman does not list, and that the
// app keeps in a folder.
func whyMissing(ctx context.Context, name, folder string) error {
	hasFiles, err := hasFilesOf(ctx, name)
	if err != nil {
		return err
	}
	if hasFiles {
		return lostVolumesError{[]string{name}}
	}
	return fmt.Errorf("the machine does not have the volume %s anymore, which the app keeps in %s", name, folder)
}

// lostVolumesError means that nobody can tell of which project some volumes are, because
// Podman has another database than the one that knew them. Their data is still there.
type lostVolumesError struct{ names []string }

func (e lostVolumesError) Error() string {
	return fmt.Sprintf("the machine has volumes whose project Podman does not know anymore, so nothing was changed: %s. "+
		"See “If Podman reports database damage” in the Nori guide.", strings.Join(e.names, ", "))
}

// hasLostLabels reports whether a volume with a name that Nori gives has no label. So is one
// that the unit of an app brings back when it starts with another database of Podman than the
// one that knew the volume.
func hasLostLabels(volume thing) bool { return len(volume.labels) == 0 }

// volumeFolder returns the folder where Podman keeps the volumes, each one in a folder with
// its name.
func volumeFolder(ctx context.Context) (string, error) {
	var output []byte
	err := answeredSoon(ctx, func(ctx context.Context) (err error) {
		output, err = run(ctx, "info", "--format", "{{.Store.VolumePath}}")
		return err
	})
	if err != nil {
		return "", fmt.Errorf("cannot find out where Podman keeps the volumes: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

// volumesIn returns the names of the volumes of Nori that have files in the folder of the
// volumes, whether Podman lists them or not.
func volumesIn(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // there was never one
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if id, isOurs := strings.CutPrefix(entry.Name(), volumeName("")); isOurs && app.IsID(id) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// hasFilesOf reports whether the machine has files of a volume.
func hasFilesOf(ctx context.Context, name string) (bool, error) {
	folder, err := volumeFolder(ctx)
	if err != nil {
		return false, err
	}
	onDisk, err := volumesIn(folder)
	return slices.Contains(onDisk, name), err
}

// settlingTime is how long a volume can be half created or half deleted by someone else than
// this process, such as the agent of another server on the same machine.
const settlingTime = 2 * time.Second

// volumesAndLost lists the volumes of the machine, and the names of the ones of Nori whose
// project nobody can tell. Podman does not list those although their files are there, or it
// has them without the labels that Nori gives, as the unit of an app brings one back.
//
// So an empty list of Podman proves nothing. It gives one too once someone put its damaged
// database away.
func volumesAndLost(ctx context.Context) (listed []thing, lost []string, err error) {
	folder, err := volumeFolder(ctx)
	if err != nil {
		return nil, nil, err
	}
	for deadline := time.Now().Add(settlingTime); ; {
		listed, lost, err = compareVolumes(ctx, folder)
		if err != nil || len(lost) == 0 || time.Now().After(deadline) {
			return listed, lost, err
		}
		if err := wait(ctx, checkInterval); err != nil {
			return nil, nil, err
		}
	}
}

// compareVolumes does what volumesAndLost does, at one moment.
func compareVolumes(ctx context.Context, folder string) (listed []thing, lost []string, err error) {
	creatingVolumes.Lock()
	defer creatingVolumes.Unlock()
	onDisk, err := volumesIn(folder)
	if err != nil {
		return nil, nil, err
	}
	if listed, err = volumes(ctx); err != nil {
		return nil, nil, err
	}
	for _, name := range onDisk {
		i := slices.IndexFunc(listed, func(t thing) bool { return t.name == name })
		_, isGoing := deletingVolumes.Load(name)
		if !isGoing && (i < 0 || listed[i].labels[projectLabel] == "") {
			lost = append(lost, name)
		}
	}
	return listed, lost, nil
}

// deletingVolumes has the names of the volumes that this process deletes now, of which there
// can be files although Podman does not list them.
var deletingVolumes sync.Map

// deleteData deletes a volume with its data.
func deleteData(ctx context.Context, name string) error {
	deletingVolumes.Store(name, true)
	defer deletingVolumes.Delete(name)
	err := act(ctx, nil, "volume", "rm", name)
	return err
}

// finishDeleting deletes the files that are left of a volume that an operation doomed.
// Podman does not know them anymore, because something interrupted it, so it gets the volume
// again first.
func finishDeleting(ctx context.Context, order app.Order, name string) error {
	deletingVolumes.Store(name, true)
	defer deletingVolumes.Delete(name)
	if err := createVolume(ctx, order.App.Project, order.Operation, name); err != nil {
		return err
	}
	return deleteData(ctx, name)
}

// doom writes down that an operation deletes volumes from now on.
func doom(journal Journal, names ...string) error {
	return journal.Keep(func(m *Made) {
		m.Doomed = append(m.Doomed, names...)
		slices.Sort(m.Doomed)
		m.Doomed = slices.Compact(m.Doomed)
	})
}

// removeVolumesOf removes the volumes that an operation created, which no app used.
func removeVolumesOf(ctx context.Context, operation string) error {
	kept, err := volumes(ctx)
	if err != nil {
		return err
	}
	for _, volume := range kept {
		if volume.labels[operationLabel] == operation {
			err = errors.Join(err, deleteData(ctx, volume.name))
		}
	}
	return err
}

// deleteVolume deletes a volume of a project with its data. One of which the machine has
// nothing is deleted already, also by an attempt that was interrupted. Podman refuses one
// that a container has, also of someone else.
//
// The unit of an app can have a volume that the server believes unused, after a change
// that was abandoned or that could not go back. While the app is between two attempts,
// it has no container, and Podman would delete its data.
func deleteVolume(ctx context.Context, order app.Order, journal Journal) (applied bool, err error) {
	project, name := order.App.Project, volumeName(order.Volume)
	if err := journal.Begin(app.Deleting); err != nil {
		return false, err
	}
	kept, err := volumes(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(kept, func(t thing) bool { return t.name == name })
	if i < 0 {
		return deleteUnlisted(ctx, order, name, journal)
	}
	if hasLostLabels(kept[i]) {
		return false, lostVolumesError{[]string{name}}
	}
	if kept[i].labels[projectLabel] != project.ID {
		return false, fmt.Errorf("the machine has %s, which Nori did not create for this project", kept[i])
	}
	written, err := units()
	if err != nil {
		return false, err
	}
	for _, unit := range written {
		if slices.Contains(unit.volumes, kept[i].name) {
			return false, fmt.Errorf("the app %s/%s still has the volume on the machine, after a change that did not end well. Apply the app again or remove it first",
				project.Name, unit.app)
		}
	}
	if err := doom(journal, name); err != nil {
		return false, err
	}
	if err := deleteData(ctx, name); err != nil {
		return false, err
	}
	return true, nil
}

// deleteUnlisted does what deleteVolume does for a volume that Podman does not list.
func deleteUnlisted(ctx context.Context, order app.Order, name string, journal Journal) (applied bool, err error) {
	hasFiles, err := hasFilesOf(ctx, name)
	if err != nil {
		return false, err
	}
	if !hasFiles {
		return true, nil
	}
	made, err := journal.Made()
	if err != nil {
		return false, err
	}
	if !slices.Contains(made.Doomed, name) {
		return false, lostVolumesError{[]string{name}}
	}
	if err := finishDeleting(ctx, order, name); err != nil {
		return false, err
	}
	return true, nil
}
