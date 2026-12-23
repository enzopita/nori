package podman

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"regexp"

	"github.com/enzopita/nori/internal/app"
)

// apply makes an app as its order says, and waits until it is ready if someone wants it to
// run. It loses what someone did to the app outside Nori, unless the order says how the
// server recorded the app. The app gets everything again: its unit, a new container and
// what it receives, which is as the order has it now. Only its volumes are the same ones.
// If the machine does not have one of them, nothing changes.
//
// Until the unit is replaced, a failure leaves the app as it was. After that, the app is
// as Nori recorded it, and there is nothing to go back to: if it does not become ready,
// systemd goes on trying.
func (a *Apps) apply(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	made, err := journal.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if made.Image == "" {
		if err := a.prepareAgain(ctx, order, confidential, journal); err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			return outcomeOf(ctx, false, withCleanup(err, clearAgain(ctx, order)))
		}
		if made, err = journal.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	if !made.Replaced {
		if err := a.replaceAll(ctx, order, made, journal); err != nil {
			return outcomeOf(ctx, false, err)
		}
	}
	if !order.Stopped {
		err = startUnit(ctx, order.App.ID, order.Document.ReadyTimeout, journal)
	}
	outcome, err := outcomeOf(ctx, true, err)
	if err != nil {
		return app.Outcome{}, err
	}
	outcome.Image, outcome.DataFolders, outcome.ImageHasCheck = made.Image, made.DataFolders, made.ImageHasCheck
	cleanBefore(ctx, order)
	return outcome, nil
}

// prepareAgain does all that comes before apply changes something that the app has. It
// can run again after an interruption. If the server does not know the folders where the
// image keeps data, because it never heard how the creation ended, this gives each one the
// volume that the creation gave it. Such a volume can have data, so it stays also if this
// fails.
func (a *Apps) prepareAgain(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) error {
	if err := refuseContainerOfOthers(ctx, order.App.ID); err != nil {
		return err
	}
	prepared, err := a.obtain(ctx, order, confidential, journal)
	if err != nil {
		return err
	}
	if prepared.previous, err = previousImage(order.App.ID); err != nil {
		return err
	}
	next, err := prepared.unit()
	if err != nil {
		return err
	}
	if !order.Stopped { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, order.App.ID, order.Document.Ports); err != nil {
			return err
		}
	}
	// The download and the other apps can take minutes, and this would lose what someone
	// did meanwhile.
	if order.Recorded != nil {
		if err := refuseDrift(ctx, order); err != nil {
			return err
		}
	}
	return journal.Keep(func(m *Made) {
		prepared.keepIn(m)
		m.Next = string(next)
	})
}

// previousImage returns the ID of the image of the revision from before, as the unit of an
// app says it, so that the app can still go back to it without the registry. It is empty if
// the unit does not say one, for example because someone removed the unit.
func previousImage(appID string) (string, error) {
	unit, err := readUnit(appID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	previous := labelsIn(unit)[previousImageLabel]
	if !imageID.MatchString(previous) { // someone can have changed it too
		return "", nil
	}
	return previous, nil
}

var imageID = regexp.MustCompile("^[0-9a-f]{64}$")

// clearAgain removes what prepareAgain left of an order that will not happen, except for
// the image and the volumes.
func clearAgain(ctx context.Context, order app.Order) error {
	return errors.Join(removeSecrets(ctx, ofOperation(order)), removeFilesOf(order.App.ID, ofOperation(order)))
}

// replaceAll gives a prepared app its unit again, and ends the container that it has. Once
// systemd stopped the app, nothing that Podman cannot do keeps it from starting again.
func (a *Apps) replaceAll(ctx context.Context, order app.Order, made Made, journal Journal) error {
	content := []byte(made.Next)
	if !order.Stopped {
		content = startingWithMachine(made.Next)
	}
	if err := a.replaceUnit(ctx, order, content, journal); err != nil {
		return err
	}
	if err := stopUnit(ctx, order.App.ID); err != nil {
		return err
	}
	err := inCheckLimit(ctx, func(ctx context.Context) error { return removeContainers(ctx, order.App.ID) })
	if err != nil {
		if interrupted(ctx) {
			return err
		}
		slog.Warn("could not remove what is left of the containers of an app, which its next start does", "app", order.App.ID, "error", err)
	}
	return journal.Keep(func(m *Made) { m.Replaced = true })
}

// replaceUnit replaces the unit of an app and what someone added to it. The app gets the
// network of its project too, which goes with the last unit that uses it.
func (a *Apps) replaceUnit(ctx context.Context, order app.Order, content []byte, journal Journal) error {
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if err := journal.Begin(app.Stopping); err != nil {
		return err
	}
	if err := reserve(ctx, order.App, true); err != nil {
		return err
	}
	if err := dropAdditions(ctx, order.App.ID); err != nil {
		return err
	}
	return writeUnit(ctx, order.App.ID, content)
}
