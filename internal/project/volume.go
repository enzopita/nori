package project

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// Volume is what the server knows of a volume.
type Volume = store.Volume

var (
	// ErrVolumeNotFound means that a project has no volume with a name.
	ErrVolumeNotFound = errors.New("the project has no volume with this name")
	// ErrVolumeElsewhere means that an app cannot use a volume, because they are on
	// different machines.
	ErrVolumeElsewhere = errors.New("an app can only use the volumes of its own machine")
	// ErrVolumeInUse means that a volume cannot be deleted, because apps use it.
	// A VolumeInUseError says which ones.
	ErrVolumeInUse = errors.New("so it cannot be deleted")
	// ErrOtherVolume means that the volume that was confirmed is not the one that has
	// the name now.
	ErrOtherVolume = errors.New("another volume has this name now, and nothing was deleted")
)

// VolumeInUseError is ErrVolumeInUse with the names of the apps, also of the ones that are
// stopped or being created.
type VolumeInUseError struct{ Apps []string }

func (e VolumeInUseError) Error() string {
	if len(e.Apps) == 1 {
		return fmt.Sprintf("the app %s uses the volume, %s", e.Apps[0], ErrVolumeInUse)
	}
	return fmt.Sprintf("the apps %s use the volume, %s", strings.Join(e.Apps, " and "), ErrVolumeInUse)
}

func (VolumeInUseError) Unwrap() error { return ErrVolumeInUse }

// Volumes describes every volume that the access token covers.
func (m *Manager) Volumes(ctx context.Context, by access.Identity) ([]Volume, error) {
	return m.control.View(by).Volumes(ctx)
}

// Volume describes a volume of the project with a name. It returns
// access.ErrProjectNotFound if there is no such project that the access token covers,
// and ErrVolumeNotFound if the project has no such volume.
func (m *Manager) Volume(ctx context.Context, by access.Identity, project, name string) (Volume, error) {
	found, err := m.control.Project(ctx, by, access.ActionReadVolume, project, app.FullName(project, name))
	if err != nil {
		return Volume{}, err
	}
	volume, err := m.control.View(by).Volume(ctx, found.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		return Volume{}, ErrVolumeNotFound
	}
	return volume, err
}

// DeleteVolume starts the operation that deletes a volume with its data, and returns
// it. It needs admin permission over the project. The ID is of the volume that a person
// confirmed. It returns access.ErrProjectNotFound if there is no such project that the
// access token covers, ErrVolumeNotFound if the project has no such volume,
// ErrOtherVolume if another one has the name now, ErrVolumeInUse if an app uses it,
// also one that is stopped or being created, a BusyError if another operation is
// deleting it, and ErrMachineOffline if the machine is not connected. The audit log has
// what was accepted or denied.
func (m *Manager) DeleteVolume(ctx context.Context, by access.Identity, project, name, id string) (Operation, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Operation{}, err
	}
	started, err := m.control.ChangeProject(ctx, by, permissions[app.DeleteVolume], access.ActionDeleteVolume, project, app.FullName(project, name),
		func(change *store.ProjectChange) (Operation, error) {
			volume, err := change.Volume(ctx, name)
			if errors.Is(err, store.ErrNotFound) {
				return Operation{}, ErrVolumeNotFound
			}
			if err != nil {
				return Operation{}, err
			}
			if volume.ID != id {
				return Operation{}, access.RefusedError{Reason: ErrOtherVolume}
			}
			started, err := change.DeleteVolume(ctx, volume)
			if err != nil {
				return Operation{}, volumeRefusal(err)
			}
			if !slices.ContainsFunc(machines, func(m access.Machine) bool { return m.Online && m.Fingerprint == volume.Machine.Fingerprint }) {
				return Operation{}, access.RefusedError{Reason: ErrMachineOffline} // which undoes the operation
			}
			return started, nil
		})
	if err != nil {
		return Operation{}, err
	}
	m.begin(started)
	return started, nil
}

// volumeRefusal says why an operation cannot use or delete a volume, if that is the
// error. The store found the volume by its name, so the name is one that exists, and
// not a value in the wrong place.
func volumeRefusal(err error) error {
	if used, ok := errors.AsType[store.UsedVolumeError](err); ok {
		return access.RefusedError{Reason: VolumeInUseError{used.Apps}}
	}
	if elsewhere, ok := errors.AsType[store.VolumeElsewhereError](err); ok {
		return access.RefusedError{Reason: fmt.Errorf("%w, and %w", ErrVolumeElsewhere, elsewhere)}
	}
	if busy, ok := errors.AsType[store.BusyVolumeError](err); ok {
		return access.RefusedError{Reason: BusyError{What: "the volume " + busy.Volume, Operation: busy.Operation}}
	}
	return err
}

// placedOf says to an agent which volume is in each folder of an app.
func placedOf(volumes []store.PlacedVolume) []app.PlacedVolume {
	var placed []app.PlacedVolume
	for _, volume := range volumes {
		placed = append(placed, app.PlacedVolume{Volume: volume.ID, Folder: volume.Folder, New: volume.Created, Shared: volume.Shared})
	}
	return placed
}

// placedAgain is placedOf for the volumes that an app has already, so that the machine
// never creates an empty one in the place of one that is gone.
func placedAgain(volumes []store.PlacedVolume) []app.PlacedVolume {
	placed := placedOf(volumes)
	for i := range placed {
		placed[i].New = false
	}
	return placed
}
