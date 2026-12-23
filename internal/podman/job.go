package podman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// runJob runs the container of a job once, and waits until it ends, however long that
// takes. It returns why the job did not end well, if it did not. An operation that goes
// on after an interruption never starts its job again, because nobody knows how far the
// job got.
func runJob(ctx context.Context, appID string, journal Journal) error {
	if err := startJob(ctx, appID, journal); err != nil {
		return err
	}
	if err := journal.Begin(app.RunningJob); err != nil {
		return err
	}
	made, err := journal.Made()
	if err != nil {
		return err
	}
	if !made.Ended {
		failure, err := waitForJob(ctx, appID, made.Tried)
		if err != nil {
			return err
		}
		// systemd forgets it once the service stops, and the machine once it starts again.
		if err := journal.Keep(func(m *Made) { m.Ended, m.Failure = true, failure }); err != nil {
			return err
		}
		made.Failure = failure
	}
	if err := stopForGood(ctx, appID); err != nil {
		slog.Error("could not stop the service of a job that ended", "app", appID, "error", err)
	}
	if made.Failure != "" {
		return errors.New(made.Failure)
	}
	return nil
}

// runAgain runs a job as it is. What the job writes has the mark of this operation, so that
// each time that it ran can be read apart.
func runAgain(ctx context.Context, order app.Order, journal Journal) (applied bool, err error) {
	made, err := journal.Made()
	if err != nil {
		return false, err
	}
	if made.Tried.IsZero() {
		if err := refuseContainerOfOthers(ctx, order.App.ID); err != nil {
			return false, err
		}
		if err := waitForDependencies(ctx, order, journal); err != nil {
			return false, err
		}
		unit, err := readUnit(order.App.ID)
		if err != nil {
			return false, err
		}
		content, err := marked(unit, order.Operation)
		if err != nil {
			return false, err
		}
		if err := writeUnit(ctx, order.App.ID, content); err != nil {
			return false, err
		}
	}
	return true, runJob(ctx, order.App.ID, journal)
}

// changeJob gives a job that is prepared its new unit, and runs it if the order says so.
// Whatever the job then does, the change stays.
func changeJob(ctx context.Context, order app.Order, made Made, journal Journal) (app.Outcome, error) {
	if made.Tried.IsZero() {
		if err := configureJob(ctx, order, made, journal); err != nil {
			return outcomeOf(ctx, false, err)
		}
	}
	var err error
	if !order.Stopped {
		err = runJob(ctx, order.App.ID, journal)
	}
	outcome, interruption := outcomeOf(ctx, true, err)
	if interruption != nil {
		return app.Outcome{}, interruption
	}
	outcome.Image, outcome.ImageHasCheck, outcome.DataFolders = made.Image, made.ImageHasCheck, made.DataFolders
	return outcome, nil
}

// configureJob gives a job that does not run its new unit. If it fails, the job has the
// one from before, unless something interrupted that too.
func configureJob(ctx context.Context, order app.Order, made Made, journal Journal) error {
	content, err := changedUnit(order, made)
	if err != nil {
		return err
	}
	if err := journal.Commit(); err != nil {
		return err
	}
	if err := writeUnit(ctx, order.App.ID, content); err != nil {
		if !interrupted(ctx) {
			err = errors.Join(err, writeUnit(ctx, order.App.ID, []byte(made.Unit)), clearChange(ctx, order))
		}
		return err
	}
	cleanBefore(ctx, order)
	return nil
}

// startJob starts the container of a job, unless the operation did that before.
func startJob(ctx context.Context, appID string, journal Journal) error {
	made, err := journal.Made()
	if err != nil || !made.Tried.IsZero() {
		return err
	}
	if err := journal.Begin(app.Starting); err != nil {
		return err
	}
	// It comes before the start, unlike for an app that goes on: if something interrupts
	// the two, the job counts as one that began.
	if err := journal.Keep(func(m *Made) { m.Tried = time.Now() }); err != nil {
		return err
	}
	if _, err := systemd.Control(ctx, "start", service(appID)); err != nil {
		slog.Warn("a job did not start", "app", appID, "error", err)
	}
	return nil
}

// longestJobInterval is how often at least Nori looks whether a job ended.
const longestJobInterval = 5 * time.Second

// waitForJob waits until a job ends that began at a moment, and returns why it did not
// end well, or nothing if it did. It fails only if something interrupts it.
func waitForJob(ctx context.Context, appID string, began time.Time) (failure string, err error) {
	for complained := false; ; {
		now, err := look(ctx, appID)
		switch {
		case err != nil:
			// The job goes on without anyone who looks at it.
			if !complained && ctx.Err() == nil {
				slog.Error("could not see whether a job ended", "app", appID, "error", err)
				complained = true
			}
		case now.phase == endedWell:
			return "", nil
		case now.phase == ended && interrupted(ctx):
			return "", ErrInterrupted
		case now.phase == ended:
			return whyNotWell(appID, now, began), nil
		}
		// The longer a job takes, the less it matters to hear at once that it ended.
		if err := wait(ctx, min(max(checkInterval, time.Since(began)/20), longestJobInterval)); err != nil {
			return "", err
		}
	}
}

// whyNotWell says why a job that began at a moment did not end well.
func whyNotWell(appID string, now appearance, began time.Time) string {
	if now.failed {
		return fmt.Sprintf("it ended with the exit code %s. %s", now.exitCode, whereToLook(appID))
	}
	if started, err := startOfMachine(); err == nil && started.After(began) {
		return "it was interrupted, because its machine started again while it ran, so nobody knows how far it got"
	}
	return "it was interrupted, because something stopped it on the machine, so nobody knows how far it got. " + whereToLook(appID)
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
		return forgetFailures(ctx, appID)
	}
	return nil
}
