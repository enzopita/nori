package podman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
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

// readyTime is how long an app without a health check has to run in a row to be
// ready. The tests build a nori of their own with a shorter one, as the flag -X of
// the linker allows. Nothing changes it in a nori that was built.
var readyTime = "10s"

// checkInterval is how often Nori looks at an app that has to become ready.
const checkInterval = 500 * time.Millisecond

// Journal is where an operation writes down how far it is, before it goes on. If Nori
// stops in the middle, the operation goes on from there when it begins again.
type Journal interface {
	// Begin writes down that a step begins. It does nothing if the step began before.
	Begin(step app.Step) error
	// Image returns the exact version of the image that the app has, or nothing while
	// the app does not exist on the machine.
	Image() (string, error)
	// KeepImage writes down that the app exists, and which version it has.
	KeepImage(image string) error
}

// ErrInterrupted means that Nori or the machine is stopping, so that nobody knows how
// an operation would have ended.
var ErrInterrupted = errors.New("nori or the machine is stopping")

// Create creates the app of an order, which was checked, and waits until the app is
// ready. It goes on from what the journal says, and fails only if it was interrupted.
// It uses the credential in confidential only for the download, and leaves nothing of
// it.
//
// Until the app exists, a failure leaves nothing of it. The app exists from just
// before its container starts for the first time: if it does not become ready then, it
// stays stopped, also when the machine starts again.
func (a *Apps) Create(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	image, err := journal.Image()
	if err != nil {
		return app.Outcome{}, err
	}
	if image == "" {
		if image, err = a.prepare(ctx, order, confidential, journal); err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			err = errors.Join(err, a.clear(ctx, order.App))
			return app.Outcome{Result: app.Failed, Reason: app.Printable(err.Error())}, nil
		}
	}
	if err := a.startFirst(ctx, order.App, image, journal); err != nil {
		if interrupted(ctx) {
			return app.Outcome{}, ErrInterrupted
		}
		if _, err := systemd.Control(ctx, "stop", service(order.App.ID)); err != nil {
			slog.Error("could not stop an app that did not become ready", "app", order.App.ID, "error", err)
		}
		return app.Outcome{Result: app.Failed, Reason: app.Printable(err.Error()), Applied: true, Image: image}, nil
	}
	return app.Outcome{Result: app.Succeeded, Applied: true, Image: image}, nil
}

// interrupted reports whether Nori or the machine is stopping. systemd stops the apps
// at the same time as Nori, so an app can end before Nori hears that it has to.
func interrupted(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	state, err := systemd.Control(ctx, "show", "--property=SystemState", "--value")
	if err != nil {
		slog.Error("could not find out whether the machine is stopping", "error", err)
	}
	return state == "stopping" || ctx.Err() != nil
}

// prepare does all that comes before the container, and returns the exact version of
// the image. It can run again after an interruption. If it fails, what is left goes
// with clear, except for the image and the settings that all apps share.
func (a *Apps) prepare(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (image string, err error) {
	if err := journal.Begin(app.Downloading); err != nil {
		return "", err
	}
	image, err = download(ctx, order, confidential.Registry)
	if err != nil {
		return "", err
	}
	content, err := appUnit(order.App, image, false)
	if err != nil {
		return "", err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if err := reserve(ctx, order.App); err != nil {
		return "", err
	}
	if err := writeUnit(ctx, order.App.ID, content); err != nil {
		return "", err
	}
	return image, journal.KeepImage(image)
}

// clear removes what prepare left of an app that will not exist, except for the image.
func (a *Apps) clear(ctx context.Context, of app.App) error {
	a.reserving.Lock()
	defer a.reserving.Unlock()
	written, err := units()
	if err != nil {
		return err
	}
	for _, unit := range written {
		if unit.labels[appLabel] != of.ID {
			continue
		}
		if err := removeUnit(ctx, of.ID); err != nil {
			return err
		}
	}
	return removeUnusedNetwork(ctx, of.Project)
}

// startFirst starts the container of a new app, and returns why the app did not
// become ready, if it did not. The app starts with the machine only once it is.
func (a *Apps) startFirst(ctx context.Context, of app.App, image string, journal Journal) error {
	if err := journal.Begin(app.Starting); err != nil {
		return err
	}
	if _, err := systemd.Control(ctx, "start", service(of.ID)); err != nil {
		slog.Error("could not start the container of an app", "app", of.ID, "error", err)
		return fmt.Errorf("the container could not start, and the machine says why: journalctl --user --unit %s", service(of.ID))
	}
	if err := journal.Begin(app.Checking); err != nil {
		return err
	}
	if err := waitUntilReady(ctx, of.ID); err != nil {
		return err
	}
	content, err := appUnit(of, image, true)
	if err != nil {
		return err
	}
	return writeUnit(ctx, of.ID, content)
}

// waitUntilReady waits until an app that started ran for long enough without
// ending, or returns how it ended.
func waitUntilReady(ctx context.Context, appID string) error {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(ready)
	first := ""
	for {
		left := time.Until(deadline)
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(min(left, checkInterval)):
		}
		now, err := look(ctx, appID)
		if err != nil {
			return err
		}
		if first == "" {
			first = now.start
		}
		if !now.runs || now.start != first {
			return fmt.Errorf("the app ended by itself with the exit code %s, and an app has to go on running", now.exitCode)
		}
		if left <= checkInterval {
			return nil
		}
	}
}

// service is what systemd calls an app.
func service(appID string) string { return containerName(appID) + ".service" }

// appearance is what systemd says of an app at one moment.
type appearance struct {
	runs     bool
	start    string // tells one start of the app from another
	exitCode string // of the last time that it ended
}

func look(ctx context.Context, appID string) (appearance, error) {
	output, err := systemd.Control(ctx, "show", "--property=ActiveState,InvocationID,ExecMainStatus", service(appID))
	if err != nil {
		return appearance{}, err
	}
	properties := readProperties(output)
	return appearance{runs: properties["ActiveState"] == "active", start: properties["InvocationID"], exitCode: properties["ExecMainStatus"]}, nil
}

// readProperties reads what systemctl show says of one unit.
func readProperties(text string) map[string]string {
	properties := map[string]string{}
	for line := range strings.Lines(text) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		properties[name] = value
	}
	return properties
}

// States returns the state of each app of this machine that did not end. systemd
// forgets one that ended well, and says that another one failed.
func States(ctx context.Context) (app.States, error) {
	output, err := systemd.Control(ctx, "show", "--property=Id,ActiveState", containerPrefix+"*.service")
	if err != nil {
		return nil, err
	}
	states := app.States{}
	for text := range strings.SplitSeq(output, "\n\n") {
		properties := readProperties(text)
		id := strings.TrimSuffix(strings.TrimPrefix(properties["Id"], containerPrefix), ".service")
		if !app.IsID(id) {
			continue // someone else gave it a name that begins like the ones of Nori
		}
		switch properties["ActiveState"] {
		case "activating":
			states[id] = app.StateStarting
		case "active", "reloading":
			states[id] = app.StateRunning
		}
	}
	return states, nil
}
