package test

import (
	"bytes"
	"os"
	"path/filepath"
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

// The app has a minute to become ready, and the machine was off for some of it, or for
// longer.
func TestTimeToBecomeReadyGoesOnWhileTheMachineIsOff(t *testing.T) {
	t.Parallel()
	const (
		limit        = time.Minute
		all          = limit + time.Hour
		almostAll    = limit - 2*time.Second
		some         = 10 * time.Second // nori then checks the app every 2 seconds
		passesSecond = `[ "$(wc -l <"$HOME/checks-of-new")" -gt 1 ]`
	)
	hasCheck := []string{"--health-cmd", "true"}
	for name, test := range map[string]struct {
		args   []string
		off    time.Duration
		check  string        // of the new revision, once the machine is back
		ran    time.Duration // for how long the container runs then
		result string
		checks int
	}{
		"for longer, and the app is healthy":                      {hasCheck, all, "true", 0, "succeeded", 1},
		"for longer, and the app is not healthy":                  {hasCheck, all, "false", 0, "undone", 1},
		"for longer, and the app would be healthy later":          {hasCheck, all, passesSecond, 0, "undone", 1},
		"for longer, and the app without a check ran for long":    {nil, all, "", time.Minute, "succeeded", 0},
		"for longer, and the app without a check hardly ran":      {nil, all, "", -time.Minute, "undone", 0},
		"for almost all of it, and the app is not healthy":        {hasCheck, almostAll, "false", 0, "undone", 1},
		"for almost all of it, and the app without a check waits": {nil, almostAll, "", -time.Minute, "undone", 0},
		"for some of it, and the app is healthy later":            {hasCheck, some, passesSecond, 0, "succeeded", 2},
		"for some of it, and the app without a check goes on":     {nil, some, "", 0, "succeeded", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("true")
			created := i.admin.createdApp("blog/web", append([]string{"--ready-timeout", limit.String()}, test.args...)...)
			started, release := i.changesUntil("checks-held", "--variable", "NEW=1")
			i.web.waitForRecord(started.ID, `"tried":`)
			kill(i.agent.cmd)
			<-i.agent.exited
			tried := time.Now().Add(-test.off)
			i.web.changesMade(started.ID, "tried", tried.Format(time.RFC3339Nano))
			i.web.keepsFile("checks-of-new", "")
			i.web.checksAppsWith(`grep -q NEW "$HOME/.config/containers/systemd/$3.container" || exit 0
echo >>"$HOME/checks-of-new"
` + test.check)

			i.web.restartsMachine(release)
			if test.ran != 0 {
				i.web.ranFor(created.ID, test.ran)
			}
			i.web.startAgent("agent")
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if left := time.Until(tried.Add(limit)); test.result == "undone" && left > 0 {
				t.Errorf("nori gave up %s before the time of the app was over", left)
			}
			checks, err := os.ReadFile(filepath.Join(i.web.home, "checks-of-new"))
			if err != nil {
				t.Fatal(err)
			}
			if got := bytes.Count(checks, []byte("\n")); got != test.checks {
				t.Errorf("nori checked the new revision %d times, want %d", got, test.checks)
			}
		})
	}
}
