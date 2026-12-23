package podman

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// arrivalTime is how long the machine waits to hear of an operation that an app already
// had when the server accepted the one that waits for it. The server sends the two at the
// same time, so any of them can come first.
const arrivalTime = time.Minute

// waitForDependencies waits until all the apps that an order depends on are where the order
// says at the same time, or returns why one of them will not be. It starts none of them. An
// operation that goes on after an interruption does not wait again once it checked that its
// app can start, because what comes next can have stopped the app already.
//
// In an import, it first waits until the operation of each of those apps ends, because an
// app that started can still turn out not to be ready.
func waitForDependencies(ctx context.Context, order app.Order, journal Journal) error {
	made, err := journal.Made()
	if err != nil || made.CanStart || order.Stopped {
		return err
	}
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return err
	}
	all := make([]*awaited, 0, len(order.Dependencies))
	for _, d := range order.Dependencies {
		a := &awaited{
			Awaited: d, fullName: app.FullName(order.App.Project.Name, d.Name), ready: ready, arrival: time.Now().Add(arrivalTime),
			untilEnd: order.Import != "",
		}
		// The time starts over after an interruption, because the machine can have started
		// again, and the other app with it.
		if err := a.begin(cmp.Or(d.ReadyTimeout, readyLimit)); err != nil {
			return err
		}
		all = append(all, a)
	}
	missing, waited := all, false
	for {
		if order.Import != "" && isClosed(journal.Stopped()) {
			return errImportCancelled
		}
		if missing, err = stillMissing(ctx, missing, journal); err != nil {
			return err
		}
		if len(missing) == 0 {
			if !waited {
				break
			}
			// One of them can have stopped while this waited for another.
			for _, a := range all {
				a.lookAgain()
			}
			missing, waited = all, false
			continue
		}
		if err := journal.Begin(app.Waiting); err != nil {
			return err
		}
		if err := wait(ctx, checkInterval); err != nil {
			return err
		}
		waited = true
	}
	// That can take minutes, and what comes next would lose what someone did meanwhile.
	if len(order.Dependencies) > 0 && order.Recorded != nil {
		return refuseDrift(ctx, order)
	}
	return nil
}

// errImportCancelled is why an app of an import was not started.
var errImportCancelled = errors.New("someone cancelled the import before the app started")

func isClosed(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

// awaited is an app for which another one waits.
type awaited struct {
	app.Awaited
	fullName string
	ready    time.Duration // for how long it runs in a row before its failures do not count
	arrived  bool          // whether the machine heard of the operation that the app had
	arrival  time.Time     // until when it can still hear of it
	untilEnd bool          // whether to wait until the operation that the app has ends
	check    appCheck      // which also has the time that the app has to get there
	left     time.Duration // of that time, from when the app got there
	exitCode string        // of the last time that it ended by itself
	ran      bool          // whether it is a job that ran since the server accepted the order
}

// begin gives the app its time from now on.
func (a *awaited) begin(timeout string) error {
	limit, err := time.ParseDuration(timeout)
	if err != nil {
		return err
	}
	a.check, a.left = appCheck{app: a.ID, timeout: timeout}, limit
	a.lookAgain()
	return nil
}

// lookAgain forgets what the check of the app found. The app has only what is left of its
// time, so one that comes and goes cannot make the wait endless.
func (a *awaited) lookAgain() {
	now := time.Now()
	a.check = appCheck{app: a.ID, timeout: a.check.timeout, begun: now, deadline: now.Add(a.left)}
}

// stillMissing looks once at the apps for which an operation waits, and returns the ones
// that are not there yet, or why one of them will not be.
func stillMissing(ctx context.Context, apps []*awaited, journal Journal) ([]*awaited, error) {
	// First what is being done, and then what that left: the other way around, an app
	// could be seen as stopped by an operation that already started it again.
	for _, a := range apps {
		if err := a.hear(journal); err != nil {
			return nil, err
		}
	}
	doing, err := journal.Others()
	if err != nil {
		return nil, err
	}
	seen, err := lookAtAll(ctx)
	if err != nil {
		return nil, err
	}
	var missing []*awaited
	for _, a := range apps {
		steps, busy := doing[a.ID]
		there, err := a.isThere(ctx, seen[a.ID], steps, busy, journal)
		if err != nil {
			return nil, err
		}
		if there {
			a.left = time.Until(a.check.deadline)
		} else {
			missing = append(missing, a)
		}
	}
	return missing, nil
}

// hear finds out whether the machine heard of the operation that the app had.
func (a *awaited) hear(journal Journal) (err error) {
	if a.arrived {
		return nil
	}
	if a.Operation == "" || time.Now().After(a.arrival) {
		a.arrived = true
		return nil
	}
	a.arrived, err = journal.Arrived(a.Operation)
	return err
}

// isThere reports whether the app got where the other one needs it, or returns why it
// will not. Its own operation, if it has one, began these steps.
func (a *awaited) isThere(ctx context.Context, now appearance, steps []app.Step, busy bool, journal Journal) (bool, error) {
	if !a.arrived {
		return false, nil
	}
	if a.Until == app.UntilEndedWell {
		if busy || now.phase != ended && now.phase != endedWell {
			return false, nil // it can take as long as it wants
		}
		return a.endedWell(journal)
	}
	if busy && (a.untilEnd || len(steps) == 0 || slices.ContainsFunc(steps, app.Step.Replaces)) {
		// The operation gives the app all its time to become ready, so there is only a little
		// more after it. The app can have another container by then, with another check.
		now, deadline := time.Now(), a.check.deadline
		if last := now.Add(firstCheckTime); last.After(deadline) {
			deadline = last
		}
		a.check = appCheck{app: a.ID, timeout: a.check.timeout, begun: now, deadline: deadline}
		return false, nil
	}
	if now.phase == waiting {
		a.exitCode = lastExitCode(a.exitCode, now.exitCode)
	}
	if there, err := a.gotThere(ctx, now); there || err != nil && !busy {
		return there, err
	}
	switch {
	case busy: // the app is as it was before its operation, which goes on
		return false, nil
	case now.phase == ended:
		return false, a.whyStopped(journal)
	case time.Now().After(a.check.deadline):
		return false, a.whyNotThere(now.failures)
	default:
		return false, nil
	}
}

// endedWell reports whether a job that does not run ended well the last time that it ran,
// or returns why it does not get there. The server said how that was when it accepted the
// order, and the job can have run since.
func (a *awaited) endedWell(journal Journal) (bool, error) {
	last, err := journal.LastRun(a.ID, a.Run)
	if err != nil {
		return false, err
	}
	if last != nil {
		a.EndedWell, a.ran = last.Result == app.Succeeded, true
	}
	if a.EndedWell {
		return true, nil
	}
	return false, a.whyStopped(journal)
}

// gotThere looks whether an app is where the other one needs it. Each condition decides
// that here.
func (a *awaited) gotThere(ctx context.Context, now appearance) (bool, error) {
	if now.phase != running {
		return false, nil
	}
	switch a.Until {
	case app.UntilStarted:
		return now.failures == 0 || now.ran >= a.ready, nil
	case app.UntilHealthy:
		a.check.find(ctx)
		if a.check.isKnown && !a.check.exists {
			return false, fmt.Errorf("it waits until %s is healthy, and that app has no health check. Give it one, or wait only until it started", a.fullName)
		}
		return a.check.exists && a.check.passes(ctx), nil
	default:
		return false, fmt.Errorf("the machine does not know when %s is %s", a.fullName, a.Until)
	}
}

// whyStopped says why an app that does not run will not get there. It returns nil if an
// operation began since, which can have stopped the app only for a moment.
func (a *awaited) whyStopped(journal Journal) error {
	doing, err := journal.Others()
	if err != nil {
		return err
	}
	if _, busy := doing[a.ID]; busy {
		return nil
	}
	_, err = readUnit(a.ID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("it depends on %s, which was not created", a.fullName)
	case err != nil:
		return err
	case a.Until == app.UntilEndedWell && a.Run == 0 && !a.ran:
		return fmt.Errorf("it depends on %s, which never ran, and nothing runs it by itself. To run it: nori app run %[1]s", a.fullName)
	case a.Until == app.UntilEndedWell:
		return fmt.Errorf("it depends on %s, which did not end well the last time that it ran, and nothing runs it again by itself. To run it: nori app run %[1]s", a.fullName)
	default:
		return fmt.Errorf("it depends on %s, which does not run, and nothing starts it. To start it: nori app start %[1]s", a.fullName)
	}
}

// whyNotThere says why an app did not get there in time. It ended by itself some times.
func (a *awaited) whyNotThere(failures int) error {
	if a.check.isDamaged() {
		return a.check.whyUnknown()
	}
	var reason strings.Builder
	fmt.Fprintf(&reason, "it depends on %s, ", a.fullName)
	switch {
	case a.Until == app.UntilStarted:
		fmt.Fprintf(&reason, "which did not start within %s.", a.check.timeout)
	case a.check.err != nil && !a.check.isKnown && failures == 0: // otherwise its container was only gone between two attempts
		return fmt.Errorf("it depends on %s, which was not healthy within %s: %w %s", a.fullName, a.check.timeout, a.check.whyUnknown(), a.whereToLook())
	default:
		fmt.Fprintf(&reason, "whose health check did not pass within %s.", a.check.timeout)
	}
	if a.exitCode != "" {
		fmt.Fprintf(&reason, " It ended by itself %s with the exit code %s.", times(failures), a.exitCode)
	}
	return fmt.Errorf("%s %s", reason.String(), a.whereToLook())
}

func (a *awaited) whereToLook() string {
	return "To see what that app wrote: nori app logs " + a.fullName
}
