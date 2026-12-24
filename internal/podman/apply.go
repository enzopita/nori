package podman

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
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
func (o *operation) apply(ctx context.Context) (app.Outcome, error) {
	made, err := o.notes.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if !made.isPrepared() {
		if err := o.prepareAgain(ctx); err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			return o.outcomeOf(ctx, false, withCleanup(err, clearAgain(ctx, o.order)))
		}
		if made, err = o.notes.Made(); err != nil {
			return app.Outcome{}, err
		}
	} else if made, err = o.goOn(ctx, made); err != nil {
		return o.outcomeOf(ctx, false, err)
	}
	if !made.Replaced {
		if err := o.replaceAll(ctx, made); err != nil {
			return o.outcomeOf(ctx, false, err)
		}
	}
	if !o.order.Stopped {
		err = o.startUnit(ctx, o.order.Document.ReadyTimeout)
	}
	made, readErr := o.notes.Made()
	if readErr != nil {
		return app.Outcome{}, readErr
	}
	// If systemd never took the start, nothing brings an app to the new value of a secret but
	// applying it again.
	applied := err == nil || o.order.Action != app.ReplaceSecret || !made.Tried.IsZero()
	outcome, err := o.outcomeOf(ctx, applied, err)
	if err != nil || !applied {
		return outcome, err
	}
	cleanBefore(ctx, o.order, made.Next)
	return made.withImage(outcome), nil
}

// goOn returns from where apply goes on after an interruption, in which someone can have
// changed the app. If its unit is the one that the operation prepared, that is where it was.
// systemd reads the units again before that, because it starts what it read last.
//
// If not, whoever applied the app again asked for what the server recorded, so the app gets
// everything again. Whoever replaced a secret asked only for another value, so this fails, and
// the app stays as that person left it.
func (o *operation) goOn(ctx context.Context, made Made) (Made, error) {
	id := o.order.App.ID
	if _, err := systemd.Control(ctx, "daemon-reload"); err != nil {
		return made, err
	}
	now, err := look(ctx, id)
	if err != nil {
		return made, err
	}
	added, err := additionsTo(id, now)
	if err != nil {
		return made, err
	}
	unit, err := readUnit(id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return made, err
	}
	isAsPrepared := err == nil && unit == string(o.unitFor(made.Next)) && len(added) == 0
	if o.order.Action == app.ReplaceSecret {
		if isAsPrepared {
			return made, nil
		}
		if !made.Installed { // so the one from before is right too
			if err := refuseDrift(ctx, o.order); !errors.Is(err, app.ErrDrift) || !o.wroteUnit() {
				return made, err
			}
		}
		return made, answerError{changedMeanwhileError{o.order.App.FullName(), now.phase != ended}}
	}
	changed, err := compareFiles(id, made.Next)
	if err != nil {
		return made, err
	}
	if isAsPrepared && len(changed) == 0 {
		return made, nil
	}
	if made.Installed { // otherwise, replaceAll does the rest
		slog.Warn("someone changed an app while its operation was interrupted, so the app gets everything again", "app", id, "operation", o.order.Operation)
		if err := o.findFirstAttempt(ctx, given); err != nil { // so that the app does not get its time again
			return made, err
		}
		if err := o.replaceUnit(ctx, made); err != nil {
			return made, err
		}
	}
	if _, err := writeFiles(o.order); err != nil {
		return made, err
	}
	return o.notes.Made()
}

// wroteUnit reports whether the operation can have written the unit that it gives the app. A
// machine that starts again runs that one, also if the operation did not go on yet.
func (o *operation) wroteUnit() bool {
	kept, err := readWritten(o.order.App.ID)
	return err != nil || kept.Unit.Digest != o.order.Recorded.Digest
}

// keepsValue reports whether an app surely has the value from before, after the operation that
// replaces its secret failed. If someone changed the app, nobody knows what it receives.
func (o *operation) keepsValue(failure error) bool {
	if errors.Is(failure, app.ErrDrift) || o.wroteUnit() {
		return false
	}
	unit, err := readUnit(o.order.App.ID)
	return err == nil && unitOf(unit).Digest == o.order.Recorded.Digest
}

// changedMeanwhileError means that someone changed an app on its machine while the operation
// that replaces a secret was interrupted.
type changedMeanwhileError struct {
	app  string // such as blog/web
	runs bool
}

func (e changedMeanwhileError) Error() string {
	is := "is stopped"
	if e.runs {
		is = "runs, and nobody knows with which value"
	}
	return fmt.Sprintf("someone changed the app on the machine before Nori finished giving it the new value, so Nori left it as it is. It %s. "+
		"To see what is different, run nori app show %s. To give it the new value, which loses those changes, run nori app apply %[2]s", is, e.app)
}

// prepareAgain does all that comes before apply changes something that the app has. It
// can run again after an interruption. If the server does not know the folders where the
// image keeps data, because it never heard how the creation ended, this gives each one the
// volume that the creation gave it. Such a volume can have data, so it stays also if this
// fails.
func (o *operation) prepareAgain(ctx context.Context) error {
	if err := refuseContainerOfOthers(ctx, o.order.App.ID); err != nil {
		return err
	}
	prepared, err := o.obtain(ctx)
	if err != nil {
		return err
	}
	if prepared.previous, err = previousImage(o.order.App.ID); err != nil {
		return err
	}
	next, err := prepared.unit()
	if err != nil {
		return err
	}
	if !o.order.Stopped { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, o.order.App.ID, o.order.Document.Ports); err != nil {
			return err
		}
	}
	// The download and the other apps can take minutes, and this would lose what someone
	// did meanwhile.
	if o.order.Recorded != nil {
		if err := refuseDrift(ctx, o.order); err != nil {
			return err
		}
	}
	return o.notes.Keep(func(m *Made) {
		prepared.keepIn(m)
		m.Next = string(next)
	})
}

// previousImage returns the ID of the image of the revision from before, so that the app can
// still go back to it without the registry. What the machine keeps of the revision says it,
// also if someone removed the unit or changed it, or if the unit is the one of a change that
// could not go back. It is empty if nothing says one.
func previousImage(appID string) (string, error) {
	kept, err := readWritten(appID)
	if err != nil {
		return "", err
	}
	if kept.Accepted != nil {
		return kept.Accepted.Previous, nil
	}
	unit, err := readUnit(appID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return imagesOf(unit).Previous, nil
}

// clearAgain removes what prepareAgain left of an order that will not happen, except for
// the image and the volumes.
func clearAgain(ctx context.Context, order app.Order) error {
	return errors.Join(removeSecrets(ctx, ofOperation(order)), removeFilesOf(order.App.ID, ofOperation(order)))
}

// replaceAll gives a prepared app its unit again, and ends the container that it has. Once
// systemd stopped the app, nothing that Podman cannot do keeps it from starting again, also
// if an interruption came before the operation wrote that down.
func (o *operation) replaceAll(ctx context.Context, made Made) error {
	if made.Installed { // before an interruption, so the app can be stopped already
		if err := refuseFoundContainerOfOthers(ctx, o.order.App.ID); err != nil {
			return err
		}
	} else if err := o.replaceUnit(ctx, made); err != nil {
		return err
	}
	if err := stopUnit(ctx, o.order.App.ID); err != nil {
		return err
	}
	err := inCheckLimit(ctx, func(ctx context.Context) error { return removeContainers(ctx, o.order.App.ID) })
	if err != nil {
		if interrupted(ctx) {
			return err
		}
		slog.Warn("could not remove what is left of the containers of an app, which its next start does", "app", o.order.App.ID, "error", err)
	}
	return o.notes.Keep(func(m *Made) { m.Replaced = true })
}

// errSlowStop means that systemd did not say in time that it stopped an app.
var errSlowStop = errors.New("the app did not stop in time")

// replaceUnit replaces the unit of an app and what someone added to it. The app gets the
// network of its project too, which goes with the last unit that uses it.
//
// If the operation did this before an interruption, the app can run what someone changed, so
// it stops first. Another interruption then leaves either something that shows that the app is
// not as prepared, or an app that only has to start. The other apps wait meanwhile, so one that
// takes long to stop fails this, and systemd goes on stopping it.
func (o *operation) replaceUnit(ctx context.Context, made Made) error {
	o.apps.reserving.Lock()
	defer o.apps.reserving.Unlock()
	if err := o.notes.Begin(app.Stopping); err != nil {
		return err
	}
	if err := reserve(ctx, o.order.App, true); err != nil {
		return err
	}
	if made.Installed {
		err := inCheckLimit(ctx, func(ctx context.Context) error {
			err := stopForGood(ctx, o.order.App.ID)
			if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errSlowStop
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	if err := dropAdditions(ctx, o.order.App.ID); err != nil {
		return err
	}
	if err := writeUnit(ctx, o.order.App.ID, o.unitFor(made.Next)); err != nil {
		return err
	}
	return o.notes.Keep(func(m *Made) { m.Installed = true })
}
