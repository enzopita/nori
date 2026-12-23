package podman

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// Apps creates and changes the apps of this machine, and what they use. The zero value is ready.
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

// CarryOut does what an order says, which was checked. It calls begin before each
// step, and gives up if begin fails. It uses what is confidential only for the download,
// and leaves nothing of it.
func (a *Apps) CarryOut(ctx context.Context, order app.Order, confidential app.Confidential, begin func(app.Step) error) app.Outcome {
	switch order.Action {
	case app.Create:
		return a.create(ctx, order, confidential, begin)
	case app.DeleteVolume:
		return outcomeOf(deleteVolume(ctx, order.App.Project, order.Volume, begin))
	default:
		return outcomeOf(false, errors.New("the machine does not know the action of the operation"))
	}
}

// outcomeOf is how an action ended that either failed for a reason or worked.
func outcomeOf(applied bool, err error) app.Outcome {
	if err != nil {
		return app.Outcome{Result: app.Failed, Reason: app.Printable(err.Error()), Applied: applied}
	}
	return app.Outcome{Result: app.Succeeded, Applied: true}
}

// create creates an app, and waits until it is ready.
//
// Until the container starts for the first time, a failure leaves nothing. From then
// on the app exists: if it does not become ready, it stays stopped, also when the
// machine starts again.
func (a *Apps) create(ctx context.Context, order app.Order, confidential app.Confidential, begin func(app.Step) error) app.Outcome {
	runs, err := a.prepare(ctx, order, confidential, begin)
	if err != nil {
		return outcomeOf(false, err)
	}
	err = a.startFirst(ctx, order.App, runs, begin)
	outcome := outcomeOf(true, err)
	outcome.Image, outcome.DataFolders = runs.image, runs.dataFolders
	if err == nil || ctx.Err() != nil { // the agent is stopping, and the app can still become ready
		return outcome
	}
	if _, err := systemd.Control(ctx, "stop", service(order.App.ID)); err != nil {
		slog.Error("could not stop an app that did not become ready", "app", order.App.ID, "error", err)
	}
	return outcome
}

// configuration is what an app runs, once the machine knows its image.
type configuration struct {
	image       string // exact version
	mounts      []app.Mount
	dataFolders []string // the ones whose mounts are there only because of the image
}

// configure adds what the image says to what an order says. The app would lose what it
// keeps in a folder of the image each time that it starts, so each one of them has a
// volume.
func configure(order app.Order, image downloaded) configuration {
	c := configuration{image: image.exact, mounts: slices.Clone(order.Volumes)}
	for _, folder := range image.folders {
		if slices.ContainsFunc(order.Volumes, func(m app.Mount) bool { return m.Folder == folder }) {
			continue
		}
		c.mounts = append(c.mounts, app.Mount{Volume: app.DataVolume(order.Operation, folder), Folder: folder, New: true})
		c.dataFolders = append(c.dataFolders, folder)
	}
	return c
}

// prepare does all that comes before the container, and returns what the container
// will run. If it fails, the machine is as it was, except for the image and the
// settings that all apps share.
func (a *Apps) prepare(ctx context.Context, order app.Order, confidential app.Confidential, begin func(app.Step) error) (configuration, error) {
	if err := begin(app.Downloading); err != nil {
		return configuration{}, err
	}
	image, err := download(ctx, order, confidential.Registry)
	if err != nil {
		return configuration{}, err
	}
	runs := configure(order, image)
	content, err := appUnit(order.App, runs, false)
	if err != nil {
		return configuration{}, err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	kept, err := volumes(ctx)
	if err != nil {
		return configuration{}, err
	}
	created, err := reserve(ctx, order.App, kept)
	if err != nil {
		return configuration{}, err
	}
	err = createVolumes(ctx, order, runs.mounts, kept)
	if err == nil {
		err = writeUnit(ctx, order.App.ID, content)
	}
	if err != nil {
		// Whatever stopped the agent must not leave half of an app.
		unstoppable := context.WithoutCancel(ctx)
		err = errors.Join(err, removeUnit(unstoppable, order.App.ID), removeVolumesOf(unstoppable, order.Operation))
		if created {
			_, removeErr := run(unstoppable, "network", "rm", networkName(order.App.Project.ID))
			err = errors.Join(err, removeErr)
		}
		return configuration{}, err
	}
	return runs, nil
}

// startFirst starts the container of a new app, and returns why the app did not
// become ready, if it did not. The app starts with the machine only once it is.
func (a *Apps) startFirst(ctx context.Context, of app.App, runs configuration, begin func(app.Step) error) error {
	if err := begin(app.Starting); err != nil {
		return err
	}
	if _, err := systemd.Control(ctx, "start", service(of.ID)); err != nil {
		slog.Error("could not start the container of an app", "app", of.ID, "error", err)
		return fmt.Errorf("the container could not start, and the machine says why: journalctl --user --unit %s", service(of.ID))
	}
	if err := begin(app.Checking); err != nil {
		return err
	}
	if err := waitUntilReady(ctx, of.ID); err != nil {
		return err
	}
	content, err := appUnit(of, runs, true)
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
