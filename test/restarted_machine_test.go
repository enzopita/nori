package test

import "testing"

// stopsBothSides ends the agent and the server at once. What the agent asked of systemd
// until then still happens.
func (i *interruption) stopsBothSides() {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.server.stop()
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
