package test

import (
	"testing"
	"time"
)

// The app comes back while the server is away, wherever the machine was in the change when
// it restarted.
func TestAgentEndsAChangeWithoutTheServerAfterItsMachineRestarted(t *testing.T) {
	t.Parallel()
	for moment, held := range map[string]string{
		"while the container from before stopped": "stops-held",
		"before the new container started":        "starts-held",
		"while the new container was checked":     "checks-held",
	} {
		for revision, test := range map[string]struct {
			variable, result string
			options          []string
		}{
			// The time counts from the first start, so the restart of the machine is in it.
			"that works":                {"B=1", "succeeded", []string{"--ready-timeout", "1m"}},
			"that ends":                 {"ENDS=1", "undone", nil},
			"that runs and is not well": {"UNWELL=1", "undone", nil},
		} {
			t.Run(moment+", to a revision "+revision, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				i.web.checksAppsWith("")
				created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--variable", "A=1")
				before := i.web.unitOfApp(created.ID)
				i.web.failsToRunAppsWith("ENDS=1")
				i.web.checksAppsWith(`! grep -q UNWELL "$HOME/.config/containers/systemd/$3.container"`)
				started, release := i.changesUntil(held, append([]string{"--variable", test.variable}, test.options...)...)
				i.stopsBothSides()

				i.web.restartsMachine(release)
				i.web.startAgentOffline()
				i.checkEndsAlone(started.ID, created, test.result)
				if now := i.web.unitOfApp(created.ID); test.result == "succeeded" {
					checkUnitHas(t, now, `Environment="`+test.variable+`"`)
				} else if now != before {
					t.Errorf("the unit of the app is\n%s\nwant the one from before:\n%s", now, before)
				}
			})
		}
	}
}

// These stop the app as a change does, so the app does not wait for the server then either.
func TestAgentEndsAnyReplacementWithoutTheServerAfterItsMachineRestarted(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"go-back", "update-image", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasAppFor(action)
			release := i.startsChange(action, created.ID)
			i.stopsBothSides()

			i.web.restartsMachine(release)
			i.web.startAgentOffline()
			i.checkEndsAlone(i.operation, created, "succeeded")
		})
	}
}

func TestAgentGoesBackWithoutTheServerAfterItsMachineRestartedMeanwhile(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	before := i.web.unitOfApp(created.ID)
	i.web.failsToRunAppsWith("ENDS=1")
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--variable", "ENDS=1", "--no-wait")
	i.admin.waitForStep(started.ID, "checking")
	release := i.web.holdsStarts()
	i.admin.waitForStep(started.ID, "going-back")
	i.stopsBothSides()

	i.web.restartsMachine(release)
	i.web.startAgentOffline()
	i.checkEndsAlone(started.ID, created, "undone")
	if now := i.web.unitOfApp(created.ID); now != before {
		t.Errorf("the unit of the app is\n%s\nwant the one from before:\n%s", now, before)
	}
}

// The machine was off for longer than the revision from before has to become ready.
func TestGoingBackHasItsTimeAgainAfterTheMachineRestarted(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m")
	i.web.checksAppsWith("exit 1")
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--ready-timeout", "", "--variable", "A=2", "--no-wait")
	i.web.waitForRecord(started.ID, `"tried_again"`)
	i.stopsBothSides()
	i.web.changesMade(started.ID, "tried_again", time.Now().Add(-time.Hour).Format(time.RFC3339Nano))

	i.web.checksAppsWith(`echo >>"$HOME/checked"; [ "$(wc -l <"$HOME/checked")" -gt 1 ]`)
	i.web.restartsMachine(func() {})
	i.web.startAgentOffline()
	i.checkEndsAlone(started.ID, created, "undone")
}

// stopsBothSides ends the agent and the server at once. What the agent asked of systemd
// until then still happens.
func (i *interruption) stopsBothSides() {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.server.stop()
}

// checkEndsAlone checks that an operation ends without the server, and that the app then
// runs. The server hears of the result once it is back.
func (i *interruption) checkEndsAlone(operation string, changed app, result string) {
	i.t.Helper()
	i.web.waitForRecord(operation, `"outcome"`)
	if state := i.web.systemd().appState(appPrefix + changed.ID); state.Active != "active" {
		i.t.Errorf("without the server, the app is %+v, want it to run", state)
	}
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(i.t, "the operation ends", func() bool { return i.admin.operation(operation).EndedAt != "" })
	if o := i.admin.operation(operation); o.Result != result {
		i.t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, result)
	}
}

func TestAgentWaitsForTheServerWhileTheAppFromBeforeRuns(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			release := i.web.makesSystemd("reloads-held")
			started := readJSON[appOperation](i.admin, append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)...)
			waitUntil(t, "systemd waits", func() bool { return i.web.systemd().makesWait("reloads-held") })
			i.web.waitForRecord(started.ID, `"stopping"`)
			i.stopsBothSides()
			release()
			i.web.startAgentOffline().waitForMessage("not connected to the server")
			time.Sleep(500 * time.Millisecond) // time to begin again, if it did not wait
			if got := i.web.containersOf(created.ID); got != 1 {
				t.Errorf("without the server, the app had %d containers, want only the one from before", got)
			}

			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
		})
	}
}

// The app stops only after the agent is back, because systemd goes on stopping it.
func TestAgentFinishesAnOperationWhoseAppStopsLater(t *testing.T) {
	t.Parallel()
	for name, arguments := range map[string][]string{
		"a change":  {"change", "blog/web", "--variable", "A=2"},
		"a restart": {"restart", "blog/web"},
		"applying":  {"apply", "blog/web"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			release := i.web.makesSystemd("stops-held")
			started := readJSON[appOperation](i.admin, append(append([]string{"app"}, arguments...), "--no-wait")...)
			waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
			i.stopsBothSides()
			i.web.startAgentOffline().waitForMessage("not connected to the server")
			release()
			i.checkEndsAlone(started.ID, created, "succeeded")
			if got := i.web.containersOf(created.ID); got != 2 {
				t.Errorf("the app had %d containers, want the one from before and another one", got)
			}
		})
	}
}

// No order leads there. The record of the operation is damaged.
func TestAgentNeverWritesAUnitWithoutAContainer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	i.web.failsToRunAppsWith("ENDS=1")
	started, release := i.changesUntil("starts-held", "--variable", "ENDS=1")
	i.stopsBothSides()
	release()
	i.web.changesMade(started.ID, "unit", "")

	i.web.startAgentOffline()
	i.web.waitForRecord(started.ID, `"outcome"`)
	checkUnitHas(t, i.web.unitOfApp(created.ID), "[Container]")
}
