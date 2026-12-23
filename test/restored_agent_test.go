package test

import (
	"strings"
	"testing"
)

// changesUntil begins a change of the app blog/web, and stops at a moment until the test
// calls release.
func (i *interruption) changesUntil(moment string, args ...string) (started appOperation, release func()) {
	i.t.Helper()
	release = i.web.makesSystemd(moment)
	started = readJSON[appOperation](i.admin, append([]string{"app", "change", "blog/web", "--no-wait"}, args...)...)
	waitUntil(i.t, "systemd waits", func() bool { return i.web.systemd().makesWait(moment) })
	return started, release
}

// restoresAgent replaces the agent with one that has a backup, and which does not run yet.
func (i *interruption) restoresAgent(backup string) {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.restoreAgent(backup)
}

func TestClosedOperationGivesAnAppBackWhatItHad(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--variable", "A=1")
	first, release := i.changesUntil("starts-held", "--variable", "A=2")
	backup := i.web.backUpAgent()
	release()
	waitUntil(t, "the change ends", func() bool { return i.admin.operation(first.ID).Result == "succeeded" })

	// Without the server, the agent goes on with the change, and the app does not work now.
	i.server.stop()
	i.restoresAgent(backup)
	i.web.checksAppsWith("exit 1")
	release = i.web.holdsChecks()
	i.web.startAgentOffline()
	i.web.waitForRecord(first.ID, `"checking"`)
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.web.waitForRecord(first.ID, `"closed":true`)
	release()
	i.web.waitForRecord(first.ID, `"outcome"`)
	checkUnitHas(t, i.web.unitOfApp(created.ID), "[Container]", `Environment="A=1"`)
	if record := i.web.recordOf(first.ID); strings.Contains(record, `"A":"2"`) {
		t.Errorf("the agent still has what the person wrote in the change:\n%s", record)
	}
}
