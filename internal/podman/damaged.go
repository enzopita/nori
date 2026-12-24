package podman

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
)

// damagedError means that files of an image can be missing on the machine, as after a loss
// of power.
type damagedError struct {
	id, name, why string
}

func (e damagedError) Error() string {
	return fmt.Sprintf("the image %s is damaged on the machine: %s. To see what is wrong, run this there, as the user nori: podman system check", e.name, e.why)
}

// stopPulls waits until Podman downloads nothing for Nori, and keeps it so until the
// caller calls the function that it returns.
func (i *images) stopPulls(ctx context.Context) (goOn func(), err error) {
	for !i.pulling.TryLock() { // to wait in Lock would keep the other downloads from beginning
		if err := wait(ctx, checkInterval); err != nil {
			return nil, err
		}
	}
	return i.pulling.Unlock, nil
}

// deleteInterrupted deletes all that the downloads left that did not end when the machine
// started again, because Podman would take it as it is. An image stays if someone else did
// something with it, and counts as damaged from then on.
func (a *Apps) deleteInterrupted(ctx context.Context) error {
	if left, err := a.downloads.interrupted(); err != nil || len(left.Names) == 0 {
		return err
	}
	goOn, err := a.images.stopPulls(ctx)
	if err != nil {
		return err
	}
	defer goOn()
	left, err := a.downloads.interrupted()
	if err != nil || len(left.Names) == 0 { // another operation did it meanwhile
		return err
	}
	storage, err := a.downloads.storedIn(ctx)
	if err != nil {
		return err
	}
	damaged, err := a.deleteNewImages(ctx, left)
	if err == nil {
		err = deleteLooseLayers(ctx, storage, filepath.Join(filepath.Dir(a.downloads.path), "loose-layers"))
	}
	if err != nil {
		return fmt.Errorf("the machine started again while Podman downloaded images, and Nori cannot delete what that left, which can be damaged: %w. "+
			"To see what is wrong, run this there, as the user nori: podman system check", err)
	}
	return a.downloads.cleared(damaged)
}

// deleteNewImages deletes the images that the machine has since some downloads began, and
// returns the IDs of the ones that stay because of what someone else did with them.
func (a *Apps) deleteNewImages(ctx context.Context, by unfinished) (stay []string, err error) {
	listed, err := listImages(ctx)
	if err != nil {
		return nil, err
	}
	a.images.writing.Lock()
	defer a.images.writing.Unlock()
	kept, err := a.images.kept()
	if err != nil {
		return nil, err
	}
	by.Names = append(by.Names, looseImage) // which stays if the agent stopped in deleteLooseLayers
	for id, now := range listed {
		if slices.Contains(by.Whole, id) {
			continue
		}
		image := kept[id]
		for _, name := range now.Names {
			// The machine can have stopped before this was in the file.
			if slices.Contains(by.Names, name) && !slices.Contains(image.Names, name) {
				image.New, image.Names = true, append(image.Names, name)
				kept[id] = image
			}
		}
		if image.whyKept(now) != "" {
			stay = append(stay, id)
			continue
		}
		if err := deleteImage(ctx, now); err != nil {
			return nil, err
		}
		delete(kept, id)
	}
	if err := a.images.keep(kept); err != nil {
		return nil, err
	}
	return stay, nil
}

// deleteDamaged deletes a damaged image, so that nothing of it is there when Podman
// downloads it again. If someone else did something with it, it stays, and the error says
// what a person can do.
func (a *Apps) deleteDamaged(ctx context.Context, damaged damagedError) error {
	goOn, err := a.images.stopPulls(ctx)
	if err != nil {
		return err
	}
	defer goOn()
	listed, err := listImages(ctx)
	if err != nil {
		return err
	}
	now, exists := listed[damaged.id]
	if !exists {
		return nil
	}
	stayed, err := a.downloads.isDamaged(damaged.id)
	if err != nil {
		return err
	}
	if _, err := inspect(ctx, damaged.id); err == nil && !stayed {
		return nil // another operation downloaded it again meanwhile
	}
	a.images.writing.Lock()
	defer a.images.writing.Unlock()
	kept, err := a.images.kept()
	if err != nil {
		return err
	}
	if why := kept[damaged.id].whyKept(now); why != "" {
		return fmt.Errorf("the image %s is damaged on the machine: %s. Nori does not delete it to download it again, because %s. "+
			"To do it yourself, remove its containers, run this there, as the user nori, and try again: podman rmi --force %s", damaged.name, damaged.why, why, damaged.id)
	}
	return deleteImage(ctx, now)
}
