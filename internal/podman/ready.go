package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// waitUntilReady waits until an app that systemd started is ready, or returns why it is
// not: its health check passed or, without one, it ran for long enough in a row. The app
// can end meanwhile, and systemd starts it again: the limit includes those attempts and
// the waits between them. It counts from the end of the first attempt to start the
// container, because before that, Podman can take minutes to prepare the files of a
// large image.
func waitUntilReady(ctx context.Context, appID string) error {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return err
	}
	limit, err := time.ParseDuration(readyLimit)
	if err != nil {
		return err
	}
	begun, exitCode := time.Now(), ""
	check := appCheck{app: appID, begun: begun, deadline: begun.Add(limit)}
	for {
		now, err := look(ctx, appID)
		if err != nil {
			return err
		}
		if now.phase == ended {
			return fmt.Errorf("the container does not start. %s", whereToLook(appID))
		}
		if now.phase == waiting {
			exitCode = now.exitCode // systemd forgets it with the next attempt
		}
		next := checkInterval
		if now.phase == running {
			check.find(ctx)
			switch {
			case check.exists && check.passes(ctx), check.isKnown && !check.exists && now.ran >= ready:
				return nil
			case check.isKnown && !check.exists:
				next = min(next, ready-now.ran)
			}
		}
		left := time.Until(check.deadline)
		if left <= 0 {
			return check.whyNotReady(now.failures, exitCode)
		}
		if err := wait(ctx, min(left, next)); err != nil {
			return err
		}
	}
}

// appCheck is the health check of an app that has to become ready.
//
// Podman runs it by itself too, but it waits for 30 seconds or more after the first
// time, when the app has hardly begun. So Nori also asks for it, first often and then
// less, as the app takes longer.
type appCheck struct {
	app             string
	begun, deadline time.Time
	isKnown, exists bool
	err             error // why it is not known whether there is one
	next            time.Time
}

// find finds out whether the app has a health check, which can be the one of its image.
// If the app ends at that moment, the next attempt has to find it out.
func (c *appCheck) find(ctx context.Context) {
	if c.isKnown {
		return
	}
	var found []struct {
		Config struct {
			Healthcheck *struct {
				Test []string `json:"Test"`
			} `json:"Healthcheck"`
		} `json:"Config"`
	}
	output, err := run(ctx, "container", "inspect", containerName(c.app))
	if err == nil {
		err = json.Unmarshal(output, &found)
	}
	if err == nil && len(found) != 1 {
		err = errors.New("the machine does not have it")
	}
	if err != nil {
		c.err = fmt.Errorf("cannot read whether the container has a health check: %w", err)
		return
	}
	check := found[0].Config.Healthcheck
	c.isKnown = true
	c.exists = check != nil && len(check.Test) > 0 && check.Test[0] != "NONE"
}

// passes runs the health check if it is time for it, and reports whether it passed.
//
// What the check prints counts as a log of the app, and can have its secrets. So nothing
// that Podman says of it goes anywhere.
func (c *appCheck) passes(ctx context.Context) bool {
	if time.Now().Before(c.next) {
		return false
	}
	// A check can take longer than the app has to become ready.
	ctx, cancel := context.WithDeadline(ctx, c.deadline)
	defer cancel()
	_, err := run(ctx, "healthcheck", "run", containerName(c.app))
	c.next = time.Now().Add(max(checkInterval, time.Since(c.begun)/5))
	return err == nil
}

// whyNotReady says why the app did not become ready in time. It ended by itself some
// times, the last one with an exit code, or never.
func (c *appCheck) whyNotReady(failures int, exitCode string) error {
	var reason strings.Builder
	switch {
	case c.exists:
		fmt.Fprintf(&reason, "its health check did not pass within %s.", readyLimit)
	case c.isKnown || c.err == nil:
		fmt.Fprintf(&reason, "it did not run for %s in a row within %s.", readyTime, readyLimit)
	default:
		fmt.Fprintf(&reason, "%s.", c.err)
	}
	if exitCode != "" {
		fmt.Fprintf(&reason, " It ended by itself %s with the exit code %s.", times(failures), exitCode)
	}
	return fmt.Errorf("%s %s", reason.String(), whereToLook(c.app))
}

// healthOfApps returns what Podman found the last times that it checked each app which
// runs and has a health check, by the ID of the app.
func healthOfApps(ctx context.Context) (map[string]health, error) {
	var listed []struct {
		Labels map[string]string `json:"Labels"`
		Status string            `json:"Status"` // such as Up 3 seconds (healthy)
	}
	if err := list(ctx, &listed, "ps", "--filter", "label="+appLabel, "--format", "json"); err != nil {
		return nil, fmt.Errorf("cannot list the containers of the apps: %w", err)
	}
	found := map[string]health{}
	for _, container := range listed {
		for _, h := range []health{checkStarting, checkPasses, checkFails} {
			if strings.HasSuffix(container.Status, "("+string(h)+")") {
				found[container.Labels[appLabel]] = h
			}
		}
	}
	return found, nil
}

// health is what Podman found when it checked an app, in its words. It is empty for one
// without a health check.
type health string

const (
	checkStarting health = "starting" // none passed yet, and not enough failed
	checkPasses   health = "healthy"
	checkFails    health = "unhealthy"
)

// stateOfHealth is the state of an app that runs, by what Podman found.
var stateOfHealth = map[health]app.State{
	"":            app.StateRunning,
	checkStarting: app.StateStarting,
	checkPasses:   app.StateHealthy,
	checkFails:    app.StateUnhealthy,
}
