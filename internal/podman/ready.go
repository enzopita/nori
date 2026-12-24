package podman

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// waitUntilReady waits until the app that systemd started is ready, or returns why it is
// not: its health check passed or, without one, it ran for long enough in a row. The app
// can end meanwhile, and systemd starts it again: the limit includes those attempts and
// the waits between them. It counts since the end of the first attempt to start the
// container, which has startLimit of its own. An empty timeout is the one of an app whose
// document has none.
//
// If the app runs when the limit comes, and Podman could not check it, that is no answerError.
func (o *operation) waitUntilReady(ctx context.Context, timeout string, since time.Time) error {
	appID := o.order.App.ID
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return err
	}
	timeout = cmp.Or(timeout, readyLimit)
	limit, err := time.ParseDuration(timeout)
	if err != nil {
		return err
	}
	if now := time.Now(); since.After(now) {
		since = now // the clock of a machine that started again can be behind for a while
	}
	exitCode := ""
	check := appCheck{app: appID, timeout: timeout, begun: since, deadline: since.Add(limit), isLate: o.goesOn}
	for {
		now, err := look(ctx, appID)
		if err != nil {
			return err
		}
		if now.phase == ended {
			return answerError{doesNotStart(appID)}
		}
		if time.Now().Before(check.deadline) { // otherwise, this looks only once, which can fail each time
			o.notes.GoesOn()
		}
		if now.phase == waiting {
			exitCode = lastExitCode(exitCode, now.exitCode) // systemd forgets it with the next attempt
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
			return check.whyNotReady(now, exitCode)
		}
		if err := wait(ctx, min(left, next)); err != nil {
			return err
		}
	}
}

func doesNotStart(appID string) error {
	return fmt.Errorf("the container does not start. %s", whereToLook(appID))
}

// appCheck is the health check of an app that has to become ready.
//
// Podman runs it by itself too, but it waits for 30 seconds or more after the first
// time, when the app has hardly begun. So Nori also asks for it, first often and then
// less, as the app takes longer.
type appCheck struct {
	app             string
	timeout         string // from begun to deadline, for a person
	begun, deadline time.Time
	isLate          bool // whether the time until deadline can be over, or almost, before the first check
	isKnown, exists bool
	takes           time.Duration // how long the check can take
	err             error         // why it is not known whether there is one, or how it ended the last time
	next            time.Time
}

// firstCheckTime is how long the first question to Podman of each kind can take at least.
const firstCheckTime = 5 * time.Second

// find finds out whether the app has a health check, which can be the one of its image.
// If the app ends at that moment, or Podman does not answer, the next attempt has to find
// it out.
func (c *appCheck) find(ctx context.Context) {
	if c.isKnown {
		return
	}
	var found []struct {
		Config struct {
			Healthcheck *healthcheck `json:"Healthcheck"`
		} `json:"Config"`
	}
	limited, cancel := context.WithDeadline(ctx, c.until(c.err == nil))
	defer cancel()
	err := answeredSoon(limited, func(ctx context.Context) error {
		return list(ctx, &found, "container", "inspect", containerName(c.app))
	})
	if errors.Is(err, errNoAnswer) && c.err != nil {
		return // what Podman said before tells more
	}
	if err == nil && len(found) != 1 {
		err = errors.New("the machine does not have it")
	}
	if err != nil {
		c.err = fmt.Errorf("cannot read whether the container has a health check: %w", err)
		return
	}
	h := found[0].Config.Healthcheck
	c.isKnown, c.exists, c.err = true, h.exists(), nil
	if c.exists {
		c.takes = cmp.Or(h.Timeout, defaultHealthTimeout)
	}
}

// until returns until when Podman can take to answer, which is until the app has to be ready.
// After an interruption, that time can be over although the app is ready, so the first
// question has some time.
func (c *appCheck) until(isFirst bool) time.Time {
	if first := time.Now().Add(firstCheckTime); isFirst && first.After(c.deadline) {
		return first
	}
	return c.deadline
}

// isDamaged reports whether nobody knows if the app has a health check because the database
// of Podman is damaged.
func (c *appCheck) isDamaged() bool { return causeIn(c.err) == Damaged }

// whyUnknown returns why nobody knows whether the app is ready. What Podman said is only for
// the log.
func (c *appCheck) whyUnknown() error {
	slog.Error("could not check the container of an app", "app", c.app, "error", c.err)
	return uncheckedContainerError{c.err}
}

// healthcheck is what Podman says of the health check of an image or of a container.
type healthcheck struct {
	Test    []string      `json:"Test"`
	Timeout time.Duration `json:"Timeout"` // 0 if nobody chose one
}

// defaultHealthTimeout is how long Podman lets a health check take if nobody chose that.
const defaultHealthTimeout = 30 * time.Second

// exists reports whether there is a check. It is nil for something that never had one.
func (h *healthcheck) exists() bool { return h != nil && len(h.Test) > 0 && h.Test[0] != "NONE" }

// passes runs the health check if it is time for it, and reports whether it passed. The first
// one of an app that is late has all the time that it can take, and some for Podman, because
// there may be no other one.
//
// What the check prints counts as a log of the app, and can have its secrets. So nothing
// that Podman says of it goes anywhere.
func (c *appCheck) passes(ctx context.Context) bool {
	now, isFirst := time.Now(), c.next.IsZero()
	until, isOver := c.until(isFirst), !now.Before(c.deadline)
	if own := now.Add(c.takes + firstCheckTime); c.isLate && isFirst && own.After(until) {
		until, isOver = own, true
	}
	if now.Before(c.next) || !now.Before(until) { // so the one from before is the last one
		return false
	}
	limited, cancel := context.WithDeadline(ctx, until) // the check can take longer than that
	defer cancel()
	err := act(limited, nil, "healthcheck", "run", containerName(c.app))
	c.next, c.err = time.Now().Add(max(checkInterval, time.Since(c.begun)/5)), nil
	tookTheRest := limited.Err() != nil && !isOver
	if err != nil && !tookTheRest && !isOfCheck(err) {
		c.err = errors.New("cannot run its health check")
	}
	return err == nil
}

// isOfCheck reports whether podman healthcheck run failed because the check ran and did not
// pass. Podman ends with 1 then. It ends with 125 if it could not run the check, and also if
// the check took longer than it may, which only what it says tells.
func isOfCheck(err error) bool {
	exit, ended := errors.AsType[*exec.ExitError](err)
	return ended && exit.ExitCode() == 1 || strings.Contains(saidIn(err), "healthcheck command exceeded timeout")
}

// whyNotReady says why the app, which is like this now, did not become ready in time. It ended
// by itself some times, the last one with an exit code, or never.
func (c *appCheck) whyNotReady(now appearance, exitCode string) error {
	// An app that does not run is not ready, also if Podman had no container to check then.
	if c.isDamaged() || c.err != nil && now.phase == running {
		return c.whyUnknown()
	}
	reason := fmt.Sprintf("it did not run for %s in a row within %s.", readyTime, c.timeout)
	if c.exists {
		reason = fmt.Sprintf("its health check did not pass within %s.", c.timeout)
	}
	return answerError{fmt.Errorf("%s%s %s", reason, endedByItself(now.failures, exitCode), whereToLook(c.app))}
}

// endedByItself says how often an app ended by itself, and the exit code of the last time. It
// goes after another sentence, and says nothing without an exit code.
func endedByItself(failures int, exitCode string) string {
	if exitCode == "" {
		return ""
	}
	return fmt.Sprintf(" It ended by itself %s with the exit code %s.", times(failures), exitCode)
}

// lastExitCode returns the exit code to tell a person of an app that ended by itself again,
// from the one of the time before, which is empty if there is none, and the one that
// systemd has now.
//
// If a container ends before systemd hears which program stands for it, systemd has only
// the exit code of the podman that started it, which is 0. So a 0 can be wrong, and never
// takes the place of another one.
func lastExitCode(before, now string) string {
	if now == "0" && before != "" {
		return before
	}
	return now
}

// healthOfApps returns what Podman found the last times that it checked each app which
// runs and has a health check, by the ID of the app.
//
// It returns a ListingError if Podman cannot say it.
func healthOfApps(ctx context.Context) (map[string]health, error) {
	ctx, cancel := context.WithTimeout(ctx, statesLimit)
	defer cancel()
	var listed []struct {
		Labels map[string]string `json:"Labels"`
		Status string            `json:"Status"` // such as Up 3 seconds (healthy)
	}
	if err := list(ctx, &listed, "ps", "--filter", "label="+appLabel, "--format", "json"); err != nil {
		return nil, ListingError{CauseOf(ctx, err), err}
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
