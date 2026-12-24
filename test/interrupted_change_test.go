package test

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// startsChange starts to change the app blog/web, which has an ID, and stops halfway:
// the server let the machine begin, and the machine waits until the test calls release.
func (i *interruption) startsChange(action, appID string) (release func()) {
	i.t.Helper()
	// The machine looks at the app before it begins, to see that nobody changed it.
	letsStart := func() {}
	switch action {
	case "stop": // which does not look at the app again
		undo := i.web.makesSystemd("reloads-held")
		release = func() {
			i.t.Helper()
			undo()
			// A systemctl that outlives its agent must not get in the way of the next one.
			waitUntil(i.t, "systemd reads the unit", func() bool { return i.web.systemd().hasRead(appID) })
		}
	case "restart":
		release = i.web.makesSystemd("checks-of-stopped-held")
	case "change", "go-back", "update-image":
		letsStart = i.web.holdsStarts()
	default:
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
		i.admin.waitForStep(i.operation, "starting")
		release = i.web.holdsChecks()
		letsStart()
		i.admin.waitForStep(i.operation, "checking")
	case "restart":
		waitUntil(i.t, "the container stops", func() bool { return i.web.systemd().appState(appPrefix+appID).Active == "inactive" })
	case "apply":
		i.admin.waitForStep(i.operation, "checking")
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
	// The time counts from the first start, so what the test stops and starts again is in it.
	created := i.admin.createdApp("blog/web", "--ready-timeout", "1m")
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

// driftOfOnlyApp returns what is different in the only app that there can be.
func (c *computer) driftOfOnlyApp() []drift {
	c.t.Helper()
	apps := c.apps()
	if len(apps) == 0 {
		return nil
	}
	return apps[0].Drift
}

func TestChangeOfAnAppGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]string{
		"start": "running", "stop": "stopped", "restart": "running", "change": "running", "go-back": "running", "update-image": "running",
		"apply": "running", "remove": removed,
	} {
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
			if drift := i.admin.driftOfOnlyApp(); len(drift) > 0 {
				t.Errorf("the app has the drift %+v, want none", drift)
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

// abandonsCreation starts to create the app blog/web, and abandons that operation once the
// container of the app runs.
func (i *interruption) abandonsCreation() {
	i.t.Helper()
	backup := i.web.backUpAgent()
	release := i.web.holdsChecks()
	i.operation = i.admin.startsApp().ID
	i.admin.waitForStep(i.operation, "checking")
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.abandons(backup)
}

// abandonsChange starts to change the app blog/web, which has an ID, and abandons that
// operation. If it ended on the machine, the server never hears of it.
func (i *interruption) abandonsChange(action, appID string, ended bool) {
	i.t.Helper()
	backup := i.web.backUpAgent()
	release := i.startsChange(action, appID)
	if ended {
		kill(i.server.cmd)
		<-i.server.exited
		release()
		i.web.waitForRecord(i.operation, `"outcome"`)
	}
	kill(i.agent.cmd)
	<-i.agent.exited
	if ended {
		i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
	} else {
		release()
	}
	i.abandons(backup)
	if o := i.admin.operation(i.operation); o.Result != "abandoned" {
		i.t.Fatalf("the operation is %s, want abandoned", o.Result)
	}
}

// Whoever asks for the revision that the server still has did not ask to undo what the
// abandoned change did on the machine. Nobody changed the app outside Nori then.
func TestSameDocumentAfterAnAbandonedChangeRepairsNothing(t *testing.T) {
	t.Parallel()
	for name, ended := range map[string]bool{
		"that had ended":         true,
		"that was not ready yet": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			i.abandonsChange("change", created.ID, ended)
			unit, containers := i.web.unitOfApp(created.ID), i.web.containersOf(created.ID)

			r := i.admin.change("change", "blog/web", "--image", "nginx:1.29")
			if r.exitCode != 0 {
				t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
			}
			for _, want := range []string{
				"The app blog/web is like that already, so nothing changed\n", "is not as Nori recorded it\n",
				"its unit file is not as Nori recorded it: " + i.web.unitPath(created.ID), "nori app apply blog/web",
			} {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("app change printed %q, want it to have %q", r.stdout, want)
				}
			}
			answered := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.29")
			if answered.Result != "succeeded" {
				t.Errorf("in JSON, the answer has %s (%s), want succeeded", answered.Result, answered.Reason)
			}
			if got, want := kindsOf(answered.Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
				t.Errorf("in JSON, the answer has the drift %q, want %q", got, want)
			}
			refused := i.admin.change("restart", "blog/web")
			for what, text := range map[string]string{"app change": r.stdout, "app show": i.admin.nori("", "app", "show", "blog/web").stdout, "app restart": refused.stderr} {
				if want := "is not as Nori recorded it"; !strings.Contains(text, want) {
					t.Errorf("%s printed %q, want it to say %q", what, text, want)
				}
				if want := "outside Nori"; strings.Contains(text, want) {
					t.Errorf("%s printed %q, want it not to say %q", what, text, want)
				}
			}
			if now := i.web.unitOfApp(created.ID); now != unit {
				t.Errorf("the unit is\n%s\nwant it as the abandoned change left it:\n%s", now, unit)
			}
			if now := i.web.containersOf(created.ID); now != containers {
				t.Errorf("the app had %d containers, want %d as before", now, containers)
			}
		})
	}
}

// Nobody knows whether the machine did what an abandoned operation says. Whatever it
// did, the server still has the app, and says how it is and what is not as recorded.
func TestAppWhoseChangeWasAbandonedShowsWhatIsDifferent(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		action string
		ended  bool     // whether the machine did all of it
		state  string   // after the operation was abandoned
		drift  []string // the kinds of it then
		again  string   // the state after the same change once more, or after apply if there is drift
	}{
		"a start that did not begin":        {"start", false, "stopped", []string{"stopped"}, "running"},
		"a start that ended":                {"start", true, "running", nil, "running"},
		"a stop that began":                 {"stop", false, "running", []string{"started"}, "stopped"},
		"a stop that ended":                 {"stop", true, "stopped", nil, "stopped"},
		"a restart that only stopped it":    {"restart", false, "stopped", []string{"stopped"}, "running"},
		"a restart that ended":              {"restart", true, "running", nil, "running"},
		"a change that was not ready yet":   {"change", false, "running", []string{"unit-changed"}, "running"},
		"a change that ended":               {"change", true, "running", []string{"unit-changed"}, "running"},
		"an update that was not ready yet":  {"update-image", false, "running", []string{"unit-changed"}, "running"},
		"an update that ended":              {"update-image", true, "running", []string{"unit-changed"}, "running"},
		"a removal that did not begin":      {"remove", false, "running", nil, removed},
		"a removal that left nothing of it": {"remove", true, "stopped", []string{"unit-missing", "stopped"}, removed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasAppFor(test.action)
			i.abandonsChange(test.action, created.ID, test.ended)
			now := i.admin.appNow()
			if now.State != test.state {
				t.Errorf("the app is %s, want %s", now.State, test.state)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the drift is %v, want %v", got, test.drift)
			}
			refused := i.admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
			if got, want := parseFailure(t, refused.stderr).Code, "app-name-taken"; got != want {
				t.Errorf("the code of another app with the name is %q, want %q", got, want)
			}

			action := test.action
			if test.drift != nil && action != "remove" {
				if r := i.admin.change(action, "blog/web", argumentsOf[action]...); r.exitCode != exitConflict {
					t.Errorf("app %s once more exited with %d, want %d: %s", action, r.exitCode, exitConflict, r.stderr)
				}
				action = "apply"
			}
			i.admin.changed(action, "blog/web", argumentsOf[action]...)
			if drift := i.admin.driftOfOnlyApp(); len(drift) != 0 {
				t.Errorf("after app %s, the app has the drift %+v, want none", action, drift)
			}
			if state := i.admin.stateOfOnlyApp(); state != test.again {
				t.Errorf("after app %s, the app is %s, want %s", action, state, test.again)
			}
			if test.again != removed {
				// The server never had one of the abandoned operation, and applying makes none.
				if now := i.admin.appNow().Revision.Number; now != 1 {
					t.Errorf("after app %s, the app is at the revision %d, want 1", action, now)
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
