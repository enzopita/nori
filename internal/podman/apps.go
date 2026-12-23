package podman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// Apps creates and changes the apps of this machine. The zero value is ready.
type Apps struct {
	// reserving is held from the check that something is free until it is taken.
	reserving sync.Mutex
}

// Times of an app. The tests build a nori of their own with shorter ones, as the
// flag -X of the linker allows. Nothing changes them in a nori that was built.
var (
	// readyTime is how long an app without a health check has to run in a row to be
	// ready.
	readyTime = "10s"
	// readyLimit is how long an app has to become ready, since it was first tried.
	readyLimit = "2m"
	// stableTime is how long an app has to run in a row for its failures to be
	// forgotten.
	stableTime = "10m"
)

// checkInterval is how often Nori looks at an app that has to become ready.
const checkInterval = 500 * time.Millisecond

// Create creates the app of an order, which was checked, and waits until the app is
// ready. It calls begin before each step, and gives up if begin fails.
//
// Until the container starts for the first time, a failure leaves nothing. From then
// on the app exists: if it does not become ready, it stays stopped, also when the
// machine starts again.
func (a *Apps) Create(ctx context.Context, order app.Order, begin func(app.Step) error) app.Outcome {
	image, err := a.prepare(ctx, order, begin)
	if err != nil {
		return app.Outcome{Result: app.Failed, Reason: app.Printable(err.Error())}
	}
	outcome := app.Outcome{Result: app.Succeeded, Applied: true, Image: image}
	if err := a.startFirst(ctx, order.App, image, begin); err != nil {
		outcome.Result, outcome.Reason = app.Failed, app.Printable(err.Error())
		if ctx.Err() != nil {
			return outcome // the agent is stopping, and the app can still become ready
		}
		if _, err := systemd.Control(ctx, "stop", service(order.App.ID)); err != nil {
			slog.Error("could not stop an app that did not become ready", "app", order.App.ID, "error", err)
		}
	}
	return outcome
}

// prepare does all that comes before the container, and returns the exact version of
// the image. If it fails, the machine is as it was, except for the image.
func (a *Apps) prepare(ctx context.Context, order app.Order, begin func(app.Step) error) (image string, err error) {
	if err := begin(app.Downloading); err != nil {
		return "", err
	}
	image, err = download(ctx, order.Document.Image)
	if err != nil {
		return "", err
	}
	content, err := appUnit(order.App, image, false)
	if err != nil {
		return "", err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	created, err := reserve(ctx, order.App)
	if err != nil {
		return "", err
	}
	if err := writeUnit(ctx, order.App.ID, content); err != nil {
		// Whatever stopped the agent must not leave half of an app.
		unstoppable := context.WithoutCancel(ctx)
		err = errors.Join(err, removeUnit(unstoppable, order.App.ID))
		if created {
			_, removeErr := run(unstoppable, "network", "rm", networkName(order.App.Project.ID))
			err = errors.Join(err, removeErr)
		}
		return "", err
	}
	return image, nil
}

// startFirst starts the container of a new app, and returns why the app did not
// become ready, if it did not. The app starts with the machine only once it is.
func (a *Apps) startFirst(ctx context.Context, of app.App, image string, begin func(app.Step) error) error {
	if err := start(ctx, of.ID, begin); err != nil {
		return err
	}
	content, err := appUnit(of, image, true)
	if err != nil {
		return err
	}
	return writeUnit(ctx, of.ID, content)
}

// start starts the container of an app that does not run, and returns why the app
// did not become ready, if it did not. systemd goes on trying then.
func start(ctx context.Context, appID string, begin func(app.Step) error) error {
	if err := begin(app.Starting); err != nil {
		return err
	}
	if _, err := systemd.Control(ctx, "start", service(appID)); err != nil {
		// Only the first attempt failed, so whether systemd makes another one decides.
		slog.Warn("an app did not start at once", "app", appID, "error", err)
	}
	if err := begin(app.Checking); err != nil {
		return err
	}
	return waitUntilReady(ctx, appID)
}

// waitUntilReady waits until an app that systemd started ran for long enough in a
// row, or returns why it did not. The app can end meanwhile, and systemd starts it
// again: the limit includes those attempts and the waits between them. It counts from
// the end of the first attempt to start the container, because before that, Podman
// can take minutes to prepare the files of a large image.
func waitUntilReady(ctx context.Context, appID string) error {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return err
	}
	limit, err := time.ParseDuration(readyLimit)
	if err != nil {
		return err
	}
	deadline, exitCode := time.Now().Add(limit), ""
	for {
		now, err := look(ctx, appID)
		if err != nil {
			return err
		}
		if now.phase == waiting {
			exitCode = now.exitCode // systemd forgets it with the next attempt
		}
		left := time.Until(deadline)
		switch {
		case now.phase == running && now.ran >= ready:
			return nil
		case now.phase == ended:
			return fmt.Errorf("the container does not start. %s", whereToLook(appID))
		case left <= 0 && exitCode == "":
			return fmt.Errorf("it did not run for %s in a row within %s. %s", readyTime, readyLimit, whereToLook(appID))
		case left <= 0:
			return fmt.Errorf("it did not run for %s in a row within %s. It ended by itself %s with the exit code %s. %s",
				readyTime, readyLimit, times(now.failures), exitCode, whereToLook(appID))
		}
		next := min(left, checkInterval)
		if now.phase == running {
			next = min(next, ready-now.ran)
		}
		if err := wait(ctx, next); err != nil {
			return err
		}
	}
}

// whereToLook says how a person finds out what happened to an app.
func whereToLook(appID string) string {
	return "Its log on the machine says why: journalctl --user --unit " + service(appID)
}

// times says how often an app ended, before the exit code that it ended with.
func times(n int) string {
	if n == 1 {
		return "once,"
	}
	return fmt.Sprintf("%d times, the last time", n)
}

// wait waits for a while, or returns why ctx ended before.
func wait(ctx context.Context, interval time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(interval):
		return nil
	}
}

// States returns the status of each app of this machine that did not end for good.
// systemd forgets the others, or says that they failed.
func States(ctx context.Context) (app.Statuses, error) {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return nil, err
	}
	seen, err := lookAtAll(ctx)
	if err != nil {
		return nil, err
	}
	statuses := app.Statuses{}
	for id, now := range seen {
		if now.phase != ended {
			statuses[id] = now.status(ready)
		}
	}
	return statuses, nil
}

// ForgetFailures makes systemd forget how many times an app failed, once it ran for
// long enough in a row. Then the next wait is the shortest one again. The container
// goes on as it is. It does so until ctx is done.
func ForgetFailures(ctx context.Context) error {
	stable, err := time.ParseDuration(stableTime)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		next := stable
		seen, err := lookAtAll(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not see which apps run well again", "error", err)
		}
		for id, now := range seen {
			if now.phase != running || now.failures == 0 {
				continue // if it starts later than this, it is not stable before the next look
			}
			if now.ran < stable {
				next = min(next, stable-now.ran)
				continue
			}
			if _, err := systemd.Control(ctx, "reset-failed", service(id)); err != nil && ctx.Err() == nil {
				slog.Error("could not forget the failures of an app that runs well again", "app", id, "error", err)
			}
		}
		if err := wait(ctx, next); err != nil {
			return nil //nolint:nilerr // the agent is stopping
		}
	}
	return nil
}
