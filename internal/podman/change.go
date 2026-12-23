package podman

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// change gives an app another configuration, and waits until it is ready.
//
// Until its container is replaced, a failure leaves the app as it was. If the app does
// not become ready after that, it gets its unit from before again, once. The journal
// has both units, so that the machine can go on or go back after an interruption. The
// volumes that the change created then stay, because the app can have written in them.
func (a *Apps) change(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	made, err := journal.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if made.Image == "" {
		err := a.prepareChange(ctx, order, confidential, journal)
		if errors.Is(err, errNoNewerImage) {
			return app.Outcome{Result: app.Succeeded, Applied: true, Image: order.Image}, nil
		}
		if err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			return outcomeOf(ctx, false, withCleanup(err, clearChange(ctx, order)))
		}
		if made, err = journal.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	if order.Document.Job {
		return changeJob(ctx, order, made, journal)
	}
	if made.Failure == "" {
		err := applyChange(ctx, order, made, journal)
		if err == nil {
			cleanBefore(ctx, order)
			return app.Outcome{Result: app.Succeeded, Applied: true, Image: made.Image, DataFolders: made.DataFolders, ImageHasCheck: made.ImageHasCheck}, nil
		}
		if interrupted(ctx) {
			return app.Outcome{}, ErrInterrupted
		}
		failure := reasonOf(ctx, err)
		if err := journal.Keep(func(m *Made) { m.Failure = failure }); err != nil {
			return app.Outcome{}, err
		}
		if made, err = journal.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	if made.Replaced && order.Document.StayAfterFailure {
		cleanBefore(ctx, order)
		return app.Outcome{
			Result: app.Failed, Reason: app.Printable(made.Failure), Applied: true,
			Image: made.Image, DataFolders: made.DataFolders, ImageHasCheck: made.ImageHasCheck,
		}, nil
	}
	err = goBack(ctx, order, made, journal)
	if err != nil && interrupted(ctx) {
		return app.Outcome{}, ErrInterrupted
	}
	now, readErr := journal.Made()
	if readErr != nil {
		return app.Outcome{}, readErr
	}
	isAsBefore := now.Restored || !now.Replaced && hasUnit(order.App.ID, now.Unit)
	if isAsBefore { // otherwise, the app can still need what the change gave it
		cleanAfter(ctx, order, ofOperation(order))
	}
	outcome := app.Outcome{Result: app.Undone, Reason: app.Printable(made.Failure)}
	if err != nil {
		var interruption error
		outcome, interruption = outcomeOf(ctx, false, whyNeither(ctx, made.Failure, err))
		if interruption != nil {
			return app.Outcome{}, interruption
		}
	}
	outcome.KeepsVolumes, outcome.DataFolders, outcome.Unrestored = true, made.DataFolders, !isAsBefore
	return outcome, nil
}

// whyNeither says why an app did not become ready with a change, and then not with what it
// had before it either.
func whyNeither(ctx context.Context, failure string, back error) error {
	const neither = "Going back did not work either"
	if why := reasonOf(ctx, back); why != failure {
		return errors.New(sentences(failure, neither+": "+why))
	}
	return errors.New(sentences(failure, neither+"."))
}

// prepareChange does all that comes before the container of an app is replaced. It
// changes nothing that the app has, and can run again after an interruption. If it
// fails, what is left are the image, and the config files, secrets and volumes of the
// operation.
func (a *Apps) prepareChange(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) error {
	if err := refuseContainerOfOthers(ctx, order.App.ID); err != nil {
		return err
	}
	prepared, err := a.obtain(ctx, order, confidential, journal)
	if err != nil {
		return err
	}
	if !order.Stopped { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, order.App.ID, order.Document.Ports); err != nil {
			return err
		}
	}
	// The download and the other apps can take minutes, and the change would lose what
	// someone did meanwhile.
	if err := refuseDrift(ctx, order); err != nil {
		return err
	}
	unit, err := readUnit(order.App.ID)
	if err != nil {
		return err
	}
	prepared.previous = labelsIn(unit)[imageLabel] // so that nobody deletes it
	next, err := prepared.unit()
	if err != nil {
		return err
	}
	return journal.Keep(func(m *Made) {
		prepared.keepIn(m)
		m.Unit, m.Next = unit, string(next)
	})
}

// clearChange removes what prepareChange left of a change that will not happen, except
// for the image. The app has its unit from before. It goes on after a failure, so that as
// little as possible stays.
func clearChange(ctx context.Context, order app.Order) error {
	return errors.Join(removeSecrets(ctx, ofOperation(order)), removeFilesOf(order.App.ID, ofOperation(order)),
		removeVolumesOf(ctx, order.Operation))
}

// applyChange gives a prepared app its new unit. If someone wants the app to run, it
// replaces the container, and returns why the app did not become ready, if it did not. It
// does nothing if the app got that far before.
func applyChange(ctx context.Context, order app.Order, made Made, journal Journal) error {
	if made.Stays {
		return nil
	}
	if order.Stopped {
		if err := journal.Commit(); err != nil {
			return err
		}
		if err := writeUnit(ctx, order.App.ID, []byte(made.Next)); err != nil {
			return err
		}
		return staysFromNowOn(journal)
	}
	if !made.Replaced {
		if err := journal.Begin(app.Stopping); err != nil {
			return err
		}
		// systemd learns the unit while the container from before still runs, so that the
		// app is down for as little as possible.
		if err := writeUnit(ctx, order.App.ID, startingWithMachine(made.Next)); err != nil {
			return err
		}
		if err := stopUnit(ctx, order.App.ID); err != nil {
			return err
		}
		if err := journal.Keep(func(m *Made) { m.Replaced = true }); err != nil {
			return err
		}
	}
	return startUnit(ctx, order.App.ID, order.Document.ReadyTimeout, journal)
}

// goBack gives an app its unit from before a change again, and waits until it is
// ready. If someone wants the app to run and it does not become ready, systemd goes on
// trying. If this fails before Made.Restored, the app can still have the unit or the
// container of the change.
func goBack(ctx context.Context, order app.Order, made Made, journal Journal) error {
	if err := journal.Begin(app.GoingBack); err != nil {
		return err
	}
	if !made.Restored {
		unit := []byte(made.Unit)
		if !order.Stopped {
			unit = startingWithMachine(made.Unit)
		}
		if err := writeUnit(ctx, order.App.ID, unit); err != nil {
			return err
		}
		if made.Replaced { // otherwise, the container from before can still run
			if err := stopUnit(ctx, order.App.ID); err != nil {
				return err
			}
		}
		if err := journal.Keep(func(m *Made) { m.Restored = true }); err != nil {
			return err
		}
	}
	if order.Stopped {
		return nil
	}
	since, err := startOnce(ctx, order.App.ID, journal, func(m *Made) *time.Time { return &m.TriedAgain })
	if err != nil {
		return err
	}
	started, err := startOfSystemd(ctx)
	if err != nil {
		return err
	}
	// If the machine started again since, it was perhaps off for longer than the app has.
	// Nothing happens to the app if it is not ready in time now, so it can have the time
	// again. A new revision does not get that, or it could keep a machine from staying on.
	if started.After(since) {
		since = started
	}
	return waitUntilReady(ctx, order.App.ID, order.ReadyTimeout, since)
}

// LeftBy reports whether the machine shows that an operation left its app without a
// container to replace it, or its job without anyone who looks at it, and did not end. The
// operation wrote down that it began to stop the app, or to run the job.
//
// What it wrote down is not enough. The container can still run, and the operation can have
// ended long ago if the agent is from a backup. So the unit of the app has to be the last
// one that the operation wrote and, unless it is a job, one that someone wants to run.
func LeftBy(ctx context.Context, order app.Order, made Made) (bool, error) {
	unit, err := readUnit(order.App.ID)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // someone removed the app since
	}
	if err != nil {
		return false, err
	}
	if order.Run != 0 { // each time that a job runs has its own mark in the unit
		return isOfOperation(unit, order.Operation), nil
	}
	wrote := order.Action == app.Restart || // which writes none
		isOfOperation(unit, order.Operation) ||
		order.Action.GivesAgain() && unit == string(startingWithMachine(made.Next)) || // which says the operation of the revision
		made.Failure != "" && unit == string(startingWithMachine(made.Unit))
	if !wrote || !strings.HasSuffix(unit, installSection) {
		return false, nil
	}
	if made.Replaced {
		return true, nil
	}
	now, err := look(ctx, order.App.ID)
	if err != nil {
		return false, err
	}
	if now.phase == ended || now.phase == waiting {
		return true, nil
	}
	if order.Action == app.Restart {
		return false, nil
	}
	return restartedWithUnit(ctx, order.App.ID)
}

// restartedWithUnit reports whether the machine started again since the unit of an app was
// written, so that no container from before runs.
func restartedWithUnit(ctx context.Context, appID string) (bool, error) {
	path, err := unitPath(appID)
	if err != nil {
		return false, err
	}
	written, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	started, err := startOfSystemd(ctx)
	return err == nil && started.After(written.ModTime()), err
}

// startOfSystemd returns when the systemd of the user started, which is after the machine
// did. No container of an app runs for longer.
func startOfSystemd(ctx context.Context) (time.Time, error) {
	output, err := systemd.Control(ctx, "show", "--property=UserspaceTimestampMonotonic", "--value")
	if err != nil {
		return time.Time{}, err
	}
	started, err := strconv.ParseInt(output, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("systemd does not say when it started: %w", err)
	}
	// The clock that systemd uses stands still while the computer sleeps, and this one does
	// not. A computer that slept before systemd started gives a time that is too early.
	var on unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &on); err != nil {
		return time.Time{}, err
	}
	return time.Now().Add(time.Duration(started)*time.Microsecond - time.Duration(on.Nano())), nil
}

// startingWithMachine returns a unit that makes the app start with the machine.
func startingWithMachine(unit string) []byte {
	if !strings.Contains(unit, "\n[Install]") {
		unit += installSection
	}
	return []byte(unit)
}

// cleanBefore is cleanAfter for a change that stays: what the app had before it goes.
func cleanBefore(ctx context.Context, order app.Order) {
	cleanAfter(ctx, order, func(name string) bool { return ofApp(order.App.ID)(name) && !ofOperation(order)(name) })
}

// cleanAfter removes the secrets and the config files that the app does not need after a
// change. If that fails, they stay until the app is changed again or removed.
func cleanAfter(ctx context.Context, order app.Order, doomed func(name string) bool) {
	if err := errors.Join(removeSecrets(ctx, doomed), removeFilesOf(order.App.ID, doomed)); err != nil {
		slog.Error("could not remove the secrets and the config files that an app does not need anymore", "app", order.App.ID, "error", err)
	}
}
