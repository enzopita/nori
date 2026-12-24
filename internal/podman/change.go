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
// not become ready after that, it gets its unit from before again, once. The notes
// have both units, so that the machine can go on or go back after an interruption. The
// volumes that the change created then stay, because the app can have written in them.
func (o *operation) change(ctx context.Context) (app.Outcome, error) {
	made, err := o.notes.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if !made.isPrepared() {
		err := o.prepareChange(ctx)
		if errors.Is(err, errNoNewerImage) {
			return app.Outcome{Result: app.Succeeded, Applied: true, Image: o.order.Image}, nil
		}
		if err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			return o.outcomeOf(ctx, false, withCleanup(err, clearChange(ctx, o.order)))
		}
		if made, err = o.notes.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	if o.order.Document.Job {
		return o.changeJob(ctx, made)
	}
	if made.Failure == "" {
		err := o.applyChange(ctx, made)
		if err == nil {
			cleanBefore(ctx, o.order, made.Next)
			return made.withImage(app.Outcome{Result: app.Succeeded, Applied: true}), nil
		}
		if interruption := o.interruptionBy(ctx, err); interruption != nil {
			return app.Outcome{}, interruption
		}
		failure := reasonOf(ctx, err)
		if err := o.notes.Keep(func(m *Made) { m.Failure = failure }); err != nil {
			return app.Outcome{}, err
		}
		if made, err = o.notes.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	if made.Replaced && o.order.Document.StayAfterFailure {
		cleanBefore(ctx, o.order, made.Next)
		return made.withImage(app.Outcome{Result: app.Failed, Reason: app.Printable(made.Failure), Applied: true}), nil
	}
	err = o.goBack(ctx, made)
	if err != nil {
		if interruption := o.interruptionBy(ctx, err); interruption != nil {
			return app.Outcome{}, interruption
		}
	}
	now, readErr := o.notes.Made()
	if readErr != nil {
		return app.Outcome{}, readErr
	}
	isAsBefore := now.Restored || !now.Replaced && hasUnit(o.order.App.ID, now.Unit)
	if isAsBefore { // otherwise, the app can still need what the change gave it
		cleanAfter(ctx, o.order, made.Unit, ofOperation(o.order))
	}
	outcome := app.Outcome{Result: app.Undone, Reason: app.Printable(made.Failure)}
	if err != nil {
		var interruption error
		outcome, interruption = o.outcomeOf(ctx, false, whyNeither(ctx, made.Failure, err))
		if interruption != nil {
			return app.Outcome{}, interruption
		}
	}
	// If systemd never took the start of what the app had, nothing starts the app.
	isDown := err != nil && now.Replaced && now.TriedAgain.IsZero()
	outcome.KeepsVolumes, outcome.DataFolders, outcome.Unrestored = true, made.DataFolders, !isAsBefore || isDown
	return outcome, nil
}

// whyNeither says why an app did not become ready with a change, and then not with what it
// had before it either.
func whyNeither(ctx context.Context, failure string, back error) error {
	const neither = "Going back did not work either"
	if why := reasonOf(ctx, back); why != failure {
		return answerError{errors.New(sentences(failure, neither+": "+why))}
	}
	return answerError{errors.New(sentences(failure, neither+"."))}
}

// prepareChange does all that comes before the container of an app is replaced. It
// changes nothing that the app has, and can run again after an interruption. If it
// fails, what is left are the image, and the config files, secrets and volumes of the
// operation.
func (o *operation) prepareChange(ctx context.Context) error {
	if err := refuseContainerOfOthers(ctx, o.order.App.ID); err != nil {
		return err
	}
	prepared, err := o.obtain(ctx)
	if err != nil {
		return err
	}
	if !o.order.Stopped { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, o.order.App.ID, o.order.Document.Ports); err != nil {
			return err
		}
	}
	// The download and the other apps can take minutes, and the change would lose what
	// someone did meanwhile.
	if err := refuseDrift(ctx, o.order); err != nil {
		return err
	}
	unit, err := readUnit(o.order.App.ID)
	if err != nil {
		return err
	}
	prepared.previous = labelsIn(unit)[imageLabel] // so that nobody deletes it
	next, err := prepared.unit()
	if err != nil {
		return err
	}
	return o.notes.Keep(func(m *Made) {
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
func (o *operation) applyChange(ctx context.Context, made Made) error {
	if made.Stays {
		return nil
	}
	if o.order.Stopped {
		if err := o.notes.Commit(); err != nil {
			return err
		}
		if err := writeUnit(ctx, o.order.App.ID, []byte(made.Next)); err != nil {
			return err
		}
		return o.staysFromNowOn()
	}
	if !made.Replaced {
		if err := o.notes.Begin(app.Stopping); err != nil {
			return err
		}
		// systemd learns the unit while the container from before still runs, so that the
		// app is down for as little as possible.
		if err := writeUnit(ctx, o.order.App.ID, startingWithMachine(made.Next)); err != nil {
			return err
		}
		if err := o.notes.Keep(func(m *Made) { m.Installed = true }); err != nil {
			return err
		}
		if err := stopUnit(ctx, o.order.App.ID); err != nil {
			return err
		}
		if err := o.notes.Keep(func(m *Made) { m.Replaced = true }); err != nil {
			return err
		}
	}
	return o.startUnit(ctx, o.order.Document.ReadyTimeout)
}

// goBack gives an app its unit from before a change again, and waits until it is
// ready. If someone wants the app to run and it does not become ready, systemd goes on
// trying. If this fails before Made.Restored, the app can still have the unit or the
// container of the change.
func (o *operation) goBack(ctx context.Context, made Made) error {
	if err := o.notes.Begin(app.GoingBack); err != nil {
		return err
	}
	if !made.Restored {
		if err := writeUnit(ctx, o.order.App.ID, o.unitFor(made.Unit)); err != nil {
			return err
		}
		if made.Replaced { // otherwise, the container from before can still run
			if err := stopUnit(ctx, o.order.App.ID); err != nil {
				return err
			}
		}
		if err := o.notes.Keep(func(m *Made) { m.Restored = true }); err != nil {
			return err
		}
	}
	if o.order.Stopped {
		return nil
	}
	if err := o.findFirstAttempt(ctx, givenBack); err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	err = o.notes.Keep(func(m *Made) {
		if m.BeganAgain.IsZero() {
			m.BeganAgain, m.BootAgain = time.Now(), boot
		}
	})
	if err != nil {
		return err
	}
	since, err := o.startOnce(ctx, givenBack)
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
	return o.waitUntilReady(ctx, o.order.ReadyTimeout, since)
}

// LeftBy reports whether the machine shows that an operation left its app without a
// container to replace it, or its job without anyone who looks at it, and did not end. The
// operation wrote down that it began to stop the app, or to run the job.
//
// What it wrote down is not enough, also if it is the last one that changed the app, as
// ReachOf says: the container can still run, and someone can have changed the app since. So
// the app has to be as the operation left it, without what someone added to its unit, with
// the config files that Nori wrote, and, unless it is a job, one that someone wants to run.
// systemd reads the units again before that, because it starts what it read last.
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
	if order.Stopped {
		return false, nil
	}
	if !isUnitLeftBy(order, made, unit) || !strings.HasSuffix(unit, installSection) {
		return false, nil
	}
	needed := unit
	if made.canGoBack(order) {
		needed += made.Unit
	}
	if changed, err := compareFiles(order.App.ID, needed); err != nil || len(changed) > 0 {
		return false, err
	}
	if _, err := systemd.Control(ctx, "daemon-reload"); err != nil {
		return false, err
	}
	now, err := look(ctx, order.App.ID)
	if err != nil {
		return false, err
	}
	added, err := additionsTo(order.App.ID, now)
	if err != nil || len(added) > 0 {
		return false, err
	}
	if made.Replaced || now.phase == ended || now.phase == waiting {
		return true, nil
	}
	if order.Action == app.Restart {
		return false, nil
	}
	return restartedWithUnit(ctx, order.App.ID)
}

// isUnitLeftBy reports whether an operation left its app with exactly this unit. The mark of
// the operation in it does not say that: it stays if someone changes the rest.
func isUnitLeftBy(order app.Order, made Made, unit string) bool {
	if order.Action == app.Restart { // which writes none
		return order.Recorded != nil && unitOf(unit).Digest == order.Recorded.Digest
	}
	return !made.Restored && unit == string(startingWithMachine(made.Next)) ||
		made.Failure != "" && unit == string(startingWithMachine(made.Unit))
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

// unitFor returns a unit as the operation gives it to the app, which starts with the machine
// if someone wants it to run.
func (o *operation) unitFor(unit string) []byte {
	if o.order.Stopped {
		return []byte(unit)
	}
	return startingWithMachine(unit)
}

// startingWithMachine returns a unit that makes the app start with the machine.
func startingWithMachine(unit string) []byte {
	if !strings.Contains(unit, "\n[Install]") {
		unit += installSection
	}
	return []byte(unit)
}

// cleanBefore is cleanAfter for a change that stays: what the app had before it goes.
func cleanBefore(ctx context.Context, order app.Order, unit string) {
	cleanAfter(ctx, order, unit, func(name string) bool { return ofApp(order.App.ID)(name) && !ofOperation(order)(name) })
}

// cleanAfter removes the secrets and the config files that the app does not need after a
// change, with the unit that the change left. If someone changed that since, or if nobody can
// tell, the app can need any of them. Then, or if this fails, they stay until the app is
// applied or changed again, or removed.
func cleanAfter(ctx context.Context, order app.Order, unit string, doomed func(name string) bool) {
	now, err := look(ctx, order.App.ID)
	var added []string
	if err == nil {
		added, err = additionsTo(order.App.ID, now)
	}
	if err != nil || len(added) > 0 || !hasUnit(order.App.ID, unit) {
		slog.Warn("an app keeps the secrets and the config files from before, because someone changed the app, or nobody can tell", "app", order.App.ID, "error", err)
		return
	}
	if err := errors.Join(removeSecrets(ctx, doomed), removeFilesOf(order.App.ID, doomed)); err != nil {
		slog.Error("could not remove the secrets and the config files that an app does not need anymore", "app", order.App.ID, "error", err)
	}
}
