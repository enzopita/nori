package project

import (
	"context"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// Volume is what the server knows of a volume.
type Volume = store.Volume

// ErrVolumeElsewhere means that an app cannot use a volume, because they are on
// different machines.
var ErrVolumeElsewhere = errors.New("an app can only use the volumes of its own machine")

// Volumes describes every volume that the access token covers.
func (m *Manager) Volumes(ctx context.Context, by access.Identity) ([]Volume, error) {
	return m.control.View(by).Volumes(ctx)
}

// volumeRefusal says why an operation cannot use a volume, if that is the error. The
// store found the volume by its name, so the name is one that exists, and not a value
// in the wrong place.
func volumeRefusal(err error) error {
	if elsewhere, ok := errors.AsType[store.VolumeElsewhereError](err); ok {
		return access.RefusedError{Reason: fmt.Errorf("%w, and %w", ErrVolumeElsewhere, elsewhere)}
	}
	if busy, ok := errors.AsType[store.BusyVolumeError](err); ok {
		return access.RefusedError{Reason: BusyError{What: "the volume " + busy.Volume, Operation: busy.Operation}}
	}
	return err
}

// mountsOf says to an agent which volume is in each folder of an app.
func mountsOf(volumes []store.PlacedVolume) []app.Mount {
	var mounts []app.Mount
	for _, volume := range volumes {
		mounts = append(mounts, app.Mount{Volume: volume.ID, Folder: volume.Folder, New: volume.Created})
	}
	return mounts
}
