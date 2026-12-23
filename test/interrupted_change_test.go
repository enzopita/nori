package test

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// startsChange starts to change the app blog/web, which has an ID, and stops halfway:
// the server let the machine begin, and the machine waits until the test calls release.
func (i *interruption) startsChange(action, appID string) (release func()) {
	i.t.Helper()
	if action == "stop" { // the only one that does not look at the app
		undo := i.web.makesSystemd("reloads-held")
		release = func() {
			i.t.Helper()
			undo()
			// A systemctl that outlives its agent must not get in the way of the next one.
			waitUntil(i.t, "systemd reads the unit", func() bool { return i.web.systemd().hasRead(appID) })
		}
	} else {
		release = i.web.holdsChecks()
	}
	args := append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)
	if action == "remove" {
		args = append(args, "--yes")
	}
	i.operation = readJSON[appOperation](i.admin, args...).ID
	switch action {
	case "start": // which has nothing to show yet
		i.web.waitForRecord(i.operation, `"allowed":true`)
	case "stop":
		// The agent asks for this right after it changed the unit. Without it, nothing reads the unit.
		waitUntil(i.t, "the agent asks systemd to read the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
	case "change", "go-back", "update-image": // which already started the new container
		i.admin.waitForStep(i.operation, "checking")
	case "restart":
		waitUntil(i.t, "the container stops", func() bool { return i.web.systemd().appState(appPrefix+appID).Active == "inactive" })
	case "remove":
		i.admin.waitForStep(i.operation, "stopping")
	}
	return release
}

// hasRead reports whether systemd read the unit of an app that does not start with the
// machine.
func (s systemd) hasRead(appID string) bool {
	loaded, err := s.loadedUnit(appPrefix + appID)
	return err == nil && len(loaded) > 0 && !strings.Contains(string(loaded), "\n[Install]\n")
}

// hasAppFor creates the app blog/web for a change that a test interrupts.
func (i *interruption) hasAppFor(action string) app {
	i.t.Helper()
	created := i.admin.createdApp("blog/web")
	switch action {
	case "start":
		i.admin.changed("stop", "blog/web")
	case "go-back":
		i.admin.changed("change", "blog/web", argumentsOf["change"]...)
	case "update-image":
		i.web.downloadsVersion(movedDigest, runtime.GOARCH)
	}
	return created
}

// removed is what stateOfOnlyApp returns once the server has no app.
const removed = "removed"

// stateOfOnlyApp returns the state of the only app that there can be.
func (c *computer) stateOfOnlyApp() string {
	c.t.Helper()
	apps := c.apps()
	if len(apps) == 0 {
		return removed
	}
	return apps[0].State
}

func TestChangeOfAnAppGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]string{"start": "running", "stop": "stopped", "restart": "running", "change": "running", "go-back": "running", "update-image": "running", "remove": removed} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasAppFor(action)
			release := i.startsChange(action, created.ID)
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.startAgent("agent")

			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
			if o := i.admin.operation(i.operation); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if state := i.admin.stateOfOnlyApp(); state != want {
				t.Errorf("the app is %s, want %s", state, want)
			}
			if want == removed {
				if traces := i.web.traces(); len(traces) > 0 {
					t.Errorf("the machine still has %v", traces)
				}
				return
			}
			if starts, want := i.web.startsWithMachine(created.ID), want == "running"; starts != want {
				t.Errorf("that the app starts with the machine is %t, want %t", starts, want)
			}
		})
	}
}

// abandons loses the agent of the operation, and lets in one from a backup that was made
// before the operation.
func (i *interruption) abandons(backup string) {
	i.t.Helper()
	i.web.restoreAgent(backup)
	restored := i.web.startAgentOffline()
	restored.waitForMessage(saysMissingOperation)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		i.t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	restored.stop()
	i.web.startAgent("agent")
	i.admin.waitForMachine("web", true)
}

// Nobody knows whether the machine did what an abandoned operation says. Whatever it
// did, the server still has the app, says how it is, and can do the same again.
func TestAppWhoseChangeWasAbandonedCanBeChangedAgain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		action string
		ended  bool   // whether the machine did all of it
		state  string // after the operation was abandoned
		again  string // the state after the same change once more
		number int    // of the revision then. The server never had one of the abandoned operation
	}{
		// An app that has to run and does not is failed, and otherwise it is stopped.
		"a start that did not begin":        {"start", false, "failed", "running", 1},
		"a start that ended":                {"start", true, "running", "running", 1},
		"a stop that began":                 {"stop", false, "running", "stopped", 1},
		"a stop that ended":                 {"stop", true, "stopped", "stopped", 1},
		"a restart that only stopped it":    {"restart", false, "failed", "running", 1},
		"a restart that ended":              {"restart", true, "running", "running", 1},
		"a change that was not ready yet":   {"change", false, "running", "running", 2},
		"a change that ended":               {"change", true, "running", "running", 2},
		"an update that was not ready yet":  {"update-image", false, "running", "running", 2},
		"an update that ended":              {"update-image", true, "running", "running", 2},
		"a removal that did not begin":      {"remove", false, "running", removed, 0},
		"a removal that left nothing of it": {"remove", true, "failed", removed, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasAppFor(test.action)
			backup := i.web.backUpAgent()
			release := i.startsChange(test.action, created.ID)
			if test.ended { // while the server is away, so that it never hears of it
				kill(i.server.cmd)
				<-i.server.exited
				release()
				i.web.waitForRecord(i.operation, `"outcome"`)
			}
			kill(i.agent.cmd)
			<-i.agent.exited
			if test.ended {
				i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
			} else {
				release()
			}
			i.abandons(backup)

			if o := i.admin.operation(i.operation); o.Result != "abandoned" {
				t.Errorf("the operation is %s, want abandoned", o.Result)
			}
			if state := i.admin.stateOfOnlyApp(); state != test.state {
				t.Errorf("the app is %s, want %s", state, test.state)
			}
			refused := i.admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
			if got, want := parseFailure(t, refused.stderr).Code, "app-name-taken"; got != want {
				t.Errorf("the code of another app with the name is %q, want %q", got, want)
			}

			if r := i.admin.change(test.action, "blog/web", argumentsOf[test.action]...); r.exitCode != 0 {
				t.Fatalf("app %s once more exited with %d: %s", test.action, r.exitCode, r.stderr)
			}
			if state := i.admin.stateOfOnlyApp(); state != test.again {
				t.Errorf("after app %s once more, the app is %s, want %s", test.action, state, test.again)
			}
			if test.again != removed {
				if now := i.admin.appNow().Revision.Number; now != test.number {
					t.Errorf("after app %s once more, the app is at the revision %d, want %d", test.action, now, test.number)
				}
				return
			}
			if traces := i.web.traces(); len(traces) > 0 {
				t.Errorf("the machine still has %v", traces)
			}
			if second := i.admin.createdApp("blog/web"); second.ID == created.ID {
				t.Error("the new app has the ID of the one that was removed")
			}
		})
	}
}

// A server that is restored from a backup made before an operation does not know it, and
// closes it. The machine is still in the middle of it, and has to know what the app had.
func TestAppGoesBackAfterTheServerForgotItsChange(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	unit := i.web.unitOfApp(created.ID)
	i.server.stop()
	backup := t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(i.data)); err != nil {
		t.Fatal(err)
	}
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.waitForMachine("web", true)
	i.web.failsToRunAppsWith("CHANGED=1")
	release := i.startsChange("change", created.ID)

	i.server.stop()
	i.server = i.admin.startServer("--data", backup, "--listen", i.server.address)
	i.agent.waitForMessage(saysOldNumber)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.waitForRecord(i.operation, `"closed":true`)
	release()

	waitUntil(t, "the app runs with the unit from before", func() bool {
		return i.web.unitOfApp(created.ID) == unit && i.web.systemd().appState(appPrefix+created.ID).Active == "active"
	})
}
