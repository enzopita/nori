package test

import (
	"testing"
	"time"
)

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
	i.checkEndsAlone(started, created, "undone")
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
func (i *interruption) checkEndsAlone(started appOperation, changed app, result string) {
	i.t.Helper()
	i.web.waitForRecord(started.ID, `"outcome"`)
	if state := i.web.systemd().appState(appPrefix + changed.ID); state.Active != "active" {
		i.t.Errorf("without the server, the app is %+v, want it to run", state)
	}
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(i.t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	if o := i.admin.operation(started.ID); o.Result != result {
		i.t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, result)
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
