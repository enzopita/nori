package podman

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// service is what systemd calls an app.
func service(appID string) string { return containerName(appID) + ".service" }

// appearance is what systemd says of an app at one moment.
type appearance struct {
	phase    phase
	failures int           // how many times it ended by itself
	ran      time.Duration // for how long it is running in a row
	exitCode string        // of the last time that it ended, unless it started again
	failed   bool          // whether systemd remembers that it ended with an error, and does not start it again
	isLoaded bool          // whether systemd has its service, which Quadlet makes from its unit
	changes  []string      // files that change its service, besides its unit
}

// phase is where an app is between one start and the next.
type phase int

const (
	ended    phase = iota // and nothing starts it again
	starting              // the container does not run yet
	running
	waiting   // it ended by itself, and systemd will start it again
	endedWell // a job did, and systemd remembers that until someone stops its service
)

// status is what the server is told of an app that did not end for good, with what
// Podman found if it checked the app. One that failed is restarting until it is ready
// again.
func (a appearance) status(ready time.Duration, found health) app.Status {
	state := app.StateStarting
	if a.phase == running {
		state = stateOfHealth[found]
	}
	isReady := state == app.StateHealthy || state == app.StateRunning && a.ran >= ready
	if a.phase == waiting || a.failures > 0 && !isReady && state != app.StateUnhealthy {
		state = app.StateRestarting
	}
	return app.Status{State: state, Failures: a.failures}
}

// statusBecause is what the server is told of an app while Podman cannot list the
// containers, for a reason. What systemd says is still true, but it does not know whether
// what runs is ready, nor how a job ended.
func (a appearance) statusBecause(reason app.StateReason) app.Status {
	status := app.Status{State: app.StateStarting, Failures: a.failures, Reason: reason}
	switch {
	case a.phase == running:
		status.State = app.StateUnknown
	case a.phase == endedWell:
		status.State = app.StateFinished
	case a.phase == waiting, a.failures > 0:
		status.State = app.StateRestarting
	case a.failed:
		status.State = app.StateFailed
	}
	return status
}

// propertiesOfApps are the ones that appearanceOf reads.
const propertiesOfApps = "--property=Id,LoadState,ActiveState,SubState,Job,NRestarts,ActiveEnterTimestampMonotonic,ExecMainStatus,Restart,FragmentPath,DropInPaths"

func look(ctx context.Context, appID string) (appearance, error) {
	output, err := systemd.Control(ctx, "show", propertiesOfApps, service(appID))
	if err != nil {
		return appearance{}, err
	}
	return appearanceOf(readProperties(output))
}

// lookAtAll returns how each app that systemd has in memory is, by its ID, and also the
// ones with these IDs. systemd forgets a service that ended well.
func lookAtAll(ctx context.Context, ids ...string) (map[string]appearance, error) {
	command := []string{"show", propertiesOfApps, containerPrefix + "*.service"}
	for _, id := range ids {
		command = append(command, service(id))
	}
	output, err := systemd.Control(ctx, command...)
	if err != nil {
		return nil, err
	}
	seen := map[string]appearance{}
	for text := range strings.SplitSeq(output, "\n\n") {
		properties := readProperties(text)
		id := strings.TrimSuffix(strings.TrimPrefix(properties["Id"], containerPrefix), ".service")
		if !app.IsID(id) {
			continue // someone else gave it a name that begins like the ones of Nori
		}
		if seen[id], err = appearanceOf(properties); err != nil {
			return nil, err
		}
	}
	return seen, nil
}

// appearanceOf reads what systemd says of the service of an app.
func appearanceOf(properties map[string]string) (appearance, error) {
	restarts, err := strconv.Atoi(properties["NRestarts"])
	if err != nil {
		return appearance{}, fmt.Errorf("systemd does not say how many times it started an app again: %w", err)
	}
	seen := appearance{
		failures: restarts, exitCode: properties["ExecMainStatus"],
		isLoaded: properties["LoadState"] == "loaded", changes: changesOf(properties),
	}
	switch properties["ActiveState"] {
	case "active", "reloading", "refreshing":
		if properties["SubState"] == "exited" {
			seen.phase = endedWell
			break
		}
		seen.phase = running
		since, err := strconv.ParseInt(properties["ActiveEnterTimestampMonotonic"], 10, 64)
		if err != nil {
			return appearance{}, fmt.Errorf("systemd does not say since when an app runs: %w", err)
		}
		var now unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
			return appearance{}, err
		}
		seen.ran = time.Duration(now.Nano()) - time.Duration(since)*time.Microsecond
	case "activating":
		seen.phase = starting
		if properties["SubState"] == "auto-restart" {
			seen.phase = waiting
			seen.failures++ // systemd counts it once the wait ends
		}
	case "deactivating":
		if properties["Job"] != "" || properties["Restart"] == "no" {
			// Until whoever asked systemd to stop it has it stopped, or until systemd knows how
			// a job ended.
			seen.phase = running
			break
		}
		seen.phase = waiting
		seen.failures++
	case "inactive":
		if properties["Job"] != "" {
			seen.phase = starting // once the ones that come before it did
		}
	case "failed":
		seen.failed = true
	}
	return seen, nil
}

// changesOf returns the files that change the service of an app and that systemd read,
// besides the one that Quadlet made from its unit: a service that replaces that one, and
// what systemctl edit and systemctl set-property write. Files that change the services
// of others too do not count, because they say nothing about this app. Fedora has some.
func changesOf(properties map[string]string) []string {
	var changes []string
	if file := properties["FragmentPath"]; file != "" && !strings.HasPrefix(filepath.Base(filepath.Dir(file)), "generator") {
		changes = append(changes, file)
	}
	for file := range strings.FieldsSeq(properties["DropInPaths"]) {
		if filepath.Base(filepath.Dir(file)) == properties["Id"]+".d" {
			changes = append(changes, file)
		}
	}
	return changes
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
