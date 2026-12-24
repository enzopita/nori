package podman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// errJobStopped is why a job that someone stopped did not end well.
var errJobStopped error = answerError{errors.New("someone stopped it before it ended")}

// runJob runs the container of a job once, and waits until it ends, however long that
// takes, or until someone stops it. It returns why the job did not end well, if it did
// not. An operation that goes on after an interruption never starts its job again, because
// nobody knows how far the job got.
func (o *operation) runJob(ctx context.Context) error {
	if err := o.startJob(ctx); err != nil {
		return err
	}
	if err := o.notes.Begin(app.RunningJob); err != nil {
		return err
	}
	made, err := o.notes.Made()
	if err != nil {
		return err
	}
	if !made.Ended {
		stopped, failure, err := waitForJob(ctx, o.order.App.ID, made, o.notes.Stopped())
		if err != nil {
			return err
		}
		made.Ended, made.Stopped, made.Failure = true, stopped, failure
		// systemd forgets it once the service stops, and the machine once it starts again.
		if err := o.notes.Keep(func(m *Made) { *m = made }); err != nil {
			return err
		}
	}
	if err := clearJob(ctx, o.order.App.ID); err != nil {
		slog.Error("could not remove what is left of a job that ended", "app", o.order.App.ID, "error", err)
	}
	switch {
	case made.Stopped:
		return errJobStopped
	case made.Failure != "":
		return answerError{errors.New(made.Failure)}
	default:
		return nil
	}
}

// runAgain runs a job as it is, or with everything that it receives as that is now if the
// order GivesAgain. What the job writes has the mark of this operation, so that each time
// that it ran can be read apart.
//
// If someone stops the job before it begins, nothing of the operation was applied: the job
// did not run, although its unit can be the one of the operation already.
func (o *operation) runAgain(ctx context.Context) (applied bool, err error) {
	made, err := o.notes.Made()
	if err != nil {
		return false, err
	}
	if made.Began.IsZero() && !made.Stays {
		if o.order.GivesAgain() {
			err = o.prepareRunAnew(ctx)
		} else {
			err = o.prepareRun(ctx)
		}
		if err != nil {
			return false, err
		}
	}
	if made.Began.IsZero() && o.order.GivesAgain() {
		content, err := o.contentOfRunAnew(ctx)
		if err != nil {
			return false, err
		}
		cleanBefore(ctx, o.order, string(content))
	}
	err = o.runJob(ctx)
	return !errors.Is(err, ErrNeverStarted), err
}

// prepareRun gives the unit of a job the mark of the operation that runs it.
func (o *operation) prepareRun(ctx context.Context) error {
	if err := refuseContainerOfOthers(ctx, o.order.App.ID); err != nil {
		return err
	}
	if err := o.waitForDependencies(ctx); err != nil {
		return err
	}
	if err := o.checkOnce(ctx, checkImage); err != nil {
		return err
	}
	if err := o.notes.Commit(); err != nil {
		return err
	}
	unit, err := readUnit(o.order.App.ID)
	if err != nil {
		return err
	}
	content, err := marked(unit, o.order.Operation)
	if err != nil {
		return err
	}
	return writeUnit(ctx, o.order.App.ID, content)
}

// prepareRunAnew does what prepareRun does, and gives the job its secrets and the rest of
// its revision again. If it fails, the job is as it was, unless something interrupted that
// too.
func (o *operation) prepareRunAnew(ctx context.Context) error {
	content, err := o.contentOfRunAnew(ctx)
	var before string
	if err == nil {
		before, err = o.unitBefore()
	}
	if err != nil {
		if interruption := o.interruptionBy(ctx, err); interruption != nil {
			return interruption
		}
		return withCleanup(err, clearAgain(ctx, o.order))
	}
	if _, err := o.replaceUnitOfJob(ctx, before, content, clearAgain); err != nil {
		return err
	}
	return o.staysFromNowOn()
}

// unitBefore returns the unit that an app had before its operation wrote one, also if an
// interruption came after that.
func (o *operation) unitBefore() (string, error) {
	made, err := o.notes.Made()
	if err != nil {
		return "", err
	}
	if made.Unit != "" {
		return made.Unit, nil
	}
	unit, err := readUnit(o.order.App.ID)
	if err != nil {
		return "", err
	}
	if err := o.notes.Keep(func(m *Made) { m.Unit = unit }); err != nil {
		return "", err
	}
	return unit, nil
}

// contentOfRunAnew returns the unit that prepareRunAnew gives to a job, once the machine
// has all that it needs.
func (o *operation) contentOfRunAnew(ctx context.Context) ([]byte, error) {
	made, err := o.notes.Made()
	if err != nil {
		return nil, err
	}
	if !made.isPrepared() {
		if err := o.prepareAgain(ctx); err != nil {
			return nil, err
		}
		if made, err = o.notes.Made(); err != nil {
			return nil, err
		}
	}
	if err := o.notes.Commit(); err != nil {
		return nil, err
	}
	return marked(made.Next, o.order.Operation)
}

// replaceUnitOfJob gives a job that does not run another unit. If it fails, the job gets the
// one from before again, and clean removes what the new one needs. If the job still has the
// new one then, all of that stays. Whatever interrupts this leaves everything as it is.
func (o *operation) replaceUnitOfJob(ctx context.Context, before string, content []byte, clean func(context.Context, app.Order) error) (isAsBefore bool, err error) {
	err = writeUnit(ctx, o.order.App.ID, content)
	if err == nil {
		return false, nil
	}
	if interruption := o.interruptionBy(ctx, err); interruption != nil {
		return false, interruption
	}
	err = withCleanup(err, writeUnit(ctx, o.order.App.ID, []byte(before)))
	if !hasUnit(o.order.App.ID, before) {
		return false, err
	}
	return true, withCleanup(err, clean(ctx, o.order))
}

// changeJob gives a job that is prepared its new unit, and runs it if the order says so.
// Whatever the job then does, the change stays.
func (o *operation) changeJob(ctx context.Context, made Made) (app.Outcome, error) {
	if !made.Stays {
		if isAsBefore, err := o.configureJob(ctx, made); err != nil {
			outcome, interruption := o.outcomeOf(ctx, false, err)
			if interruption == nil && !isAsBefore {
				outcome.KeepsVolumes, outcome.DataFolders, outcome.Unrestored = true, made.DataFolders, true
			}
			return outcome, interruption
		}
	}
	if made.Began.IsZero() {
		cleanBefore(ctx, o.order, made.Next)
	}
	var err error
	if !o.order.Stopped {
		err = o.runJob(ctx)
	}
	outcome, interruption := o.outcomeOf(ctx, true, err)
	if interruption != nil {
		return app.Outcome{}, interruption
	}
	return made.withImage(outcome), nil
}

// configureJob gives a job that does not run its new unit. If it fails, it says whether the
// job is as it was.
func (o *operation) configureJob(ctx context.Context, made Made) (isAsBefore bool, err error) {
	if err := o.notes.Commit(); err != nil {
		return false, err
	}
	if isAsBefore, err := o.replaceUnitOfJob(ctx, made.Unit, []byte(made.Next), clearChange); err != nil {
		return isAsBefore, err
	}
	return false, o.staysFromNowOn()
}

// startJob starts the container of a job, unless the operation did that before. If something
// interrupts it right before the start, the job counts as one that began.
func (o *operation) startJob(ctx context.Context) error {
	made, err := o.notes.Made()
	if err != nil || !made.Began.IsZero() {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	if err := o.notes.Start(boot); err != nil {
		return err
	}
	if _, err := systemd.Control(ctx, "start", service(o.order.App.ID)); err != nil {
		slog.Warn("a job did not start", "app", o.order.App.ID, "error", err)
	}
	return nil
}

// longestJobInterval is how often at least Nori looks whether a job ended.
const longestJobInterval = 5 * time.Second

// waitForJob waits until a job ends that an operation began. It makes the job end once
// stop is closed. It returns whether the job ended because of that, or otherwise why it did
// not end well, if it did not. It fails only if something interrupts it.
func waitForJob(ctx context.Context, appID string, made Made, stop <-chan struct{}) (stopped bool, failure string, err error) {
	for complained := false; ; {
		select {
		case <-stop:
			stopped, stop = true, nil
		default:
		}
		end := jobEnd{}
		now, err := look(ctx, appID)
		if err == nil && now.phase == endedWell {
			if end, err = readJobEnd(ctx, appID); err != nil && stopped {
				err = nil // to stop it needs nothing from Podman
			}
		}
		switch {
		case err != nil: // the job goes on without anyone who looks at it
		case end.ended:
			return false, end.failure, nil
		case now.phase == ended && interrupted(ctx):
			return false, "", ErrInterrupted
		case now.phase == ended && stopped:
			return true, "", nil
		case now.phase == ended:
			return false, whyNotWell(appID, now, made.Boot), nil
		case stopped:
			err = stopUnit(ctx, appID)
			if err == nil {
				continue
			}
		}
		if err != nil && !complained && ctx.Err() == nil {
			slog.Error("could not see whether a job ended, or could not stop it", "app", appID, "error", err)
			complained = true
		}
		// The longer a job takes, the less it matters to hear at once that it ended.
		select {
		case <-ctx.Done():
			return false, "", ctx.Err()
		case <-stop:
		case <-time.After(min(max(checkInterval, time.Since(made.Began)/20), longestJobInterval)):
		}
	}
}

// jobEnd is whether the container of a job ended, and why it did not end well, if it did
// not.
type jobEnd struct {
	ended   bool
	failure string
}

// readJobEnd returns how a job ended of which systemd says that it ended well. That can be
// wrong: if the container ends before systemd hears which program stands for it, systemd has
// only the exit code of the podman that started it, which is 0.
func readJobEnd(ctx context.Context, appID string) (jobEnd, error) {
	var listed []struct {
		Exited   bool `json:"Exited"`
		ExitCode int  `json:"ExitCode"`
	}
	err := answeredSoon(ctx, func(ctx context.Context) error {
		return list(ctx, &listed, "ps", "--all", "--filter", "name=^"+containerName(appID)+"$", "--format", "json")
	})
	if err != nil {
		return jobEnd{}, fmt.Errorf("cannot read how the container of the job ended: %w", err)
	}
	switch {
	case len(listed) == 0:
		return jobEnd{true, "something removed its container before Nori saw how it ended, so nobody knows whether it ended well. " + whereToLook(appID)}, nil
	case listed[0].Exited && listed[0].ExitCode != 0:
		return jobEnd{true, endedWith(strconv.Itoa(listed[0].ExitCode), appID)}, nil
	default:
		return jobEnd{ended: listed[0].Exited}, nil
	}
}

func endedWith(exitCode, appID string) string {
	return fmt.Sprintf("it ended with the exit code %s. %s", exitCode, whereToLook(appID))
}

// whyNotWell says why a job did not end well that began in a start of the machine.
func whyNotWell(appID string, now appearance, boot string) string {
	if now.failed {
		return endedWith(now.exitCode, appID)
	}
	if current, err := bootID(); err == nil && current != boot {
		return "it was interrupted, because its machine started again while it ran, so nobody knows how far it got"
	}
	return "it was interrupted, because something stopped it on the machine, so nobody knows how far it got. " + whereToLook(appID)
}

// clearJob leaves nothing of a job that ended but its unit. Nothing starts the job again by
// itself, which would replace the container that a loss of power leaves.
func clearJob(ctx context.Context, appID string) error {
	if err := stopForGood(ctx, appID); err != nil {
		return err
	}
	return removeContainers(ctx, appID)
}

// bootID returns the ID that Linux gave to this start of the machine. Unlike the time of the
// start, it is right while the clock is not, as in a machine that has just started.
func bootID() (string, error) {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id)), err
}

// stopForGood stops an app, and makes systemd forget how it ended.
func stopForGood(ctx context.Context, appID string) error {
	now, err := look(ctx, appID)
	if err != nil {
		return err
	}
	if now.phase != ended {
		if err := stopUnit(ctx, appID); err != nil {
			return err
		}
		if now, err = look(ctx, appID); err != nil {
			return err
		}
	}
	if now.failed {
		// systemd would go on listing the service, even without its unit.
		return resetFailed(ctx, appID)
	}
	return nil
}
