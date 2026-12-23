package podman

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/enzopita/nori/internal/app"
)

// volumeName is what Podman calls a volume. As with an app, the ID makes sure that
// nothing has the name by accident.
func volumeName(id string) string { return "nori-volume-" + id }

// creatingVolumes is held from the check that the machine does not have a volume until it
// does, because the apps of an import can share a new one.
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
		case found && (kept[i].labels[projectLabel] != project.ID || mount.New && kept[i].labels[operationLabel] != creator):
			return fmt.Errorf("the machine has %s, which Nori did not create for this app", kept[i])
		case found || created[mount.Volume]:
			continue
		case !mount.New:
			return fmt.Errorf("the machine does not have the volume %s anymore, which the app keeps in %s", name, mount.Folder)
		}
		if _, err := run(ctx, "volume", "create", "--label", projectLabel+"="+project.ID,
			"--label", rangeLabel+"="+strconv.Itoa(project.IDRange), "--label", operationLabel+"="+creator, name); err != nil {
			return err
		}
		created[mount.Volume] = true
	}
	return nil
}

// removeVolumesOf removes the volumes that an operation created, which no app used.
func removeVolumesOf(ctx context.Context, operation string) error {
	kept, err := volumes(ctx)
	if err != nil {
		return err
	}
	for _, volume := range kept {
		if volume.labels[operationLabel] == operation {
			_, removeErr := run(ctx, "volume", "rm", volume.name)
			err = errors.Join(err, removeErr)
		}
	}
	return err
}

// deleteVolume deletes a volume of a project with its data. One that the machine does
// not have is deleted already, also by an attempt that was interrupted. Podman refuses
// one that a container has, also of someone else.
//
// The unit of an app can have a volume that the server believes unused, after a change
// that was abandoned or that could not go back. While the app is between two attempts,
// it has no container, and Podman would delete its data.
func deleteVolume(ctx context.Context, project app.Project, id string, journal Journal) (applied bool, err error) {
	if err := journal.Begin(app.Deleting); err != nil {
		return false, err
	}
	kept, err := volumes(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(kept, func(t thing) bool { return t.name == volumeName(id) })
	if i < 0 {
		return true, nil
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
	if _, err := run(ctx, "volume", "rm", kept[i].name); err != nil {
		return false, err
	}
	return true, nil
}
