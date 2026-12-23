package podman

import (
	"context"
	"fmt"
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
	if _, err := inspect(ctx, damaged.id); err == nil {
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
