package test

import (
	"slices"
	"testing"
	"time"
)

// The agent goes on alone only with a replacement that already interrupted an app. These
// are the operations that look like one, and the ones that the agent knows to be over.
func TestAgentAsksTheServerBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaves     func(i *interruption, id string) (operation string) // without an agent and a server
		result     string
		containers int // that the operation still gives to the app, once the server is back
	}{
		"with a restart that did not stop the app before the machine restarted": {(*interruption).leavesARestart, "succeeded", 1},
		"with a change whose app was removed since":                             {(*interruption).leavesAChangeOfARemovedApp, "succeeded", 0},
		"with a download that was cancelled":                                    {(*interruption).leavesACancelledDownload, "cancelled", 0},
		"with a change that ended":                                              {(*interruption).leavesAChangeThatEnded, "succeeded", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			operation := test.leaves(i, created.ID)
			traces, containers, downloads := i.web.traces(), i.web.containersOf(created.ID), i.web.downloads()

			i.web.startAgentOffline().waitForMessage("not connected to the server")
			time.Sleep(500 * time.Millisecond) // time to go on, if it did not wait
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("without the server, the app had %d containers, want still %d", got, containers)
			}
			if got := i.web.traces(); !slices.Equal(got, traces) {
				t.Errorf("without the server, the machine has %v, want still %v", got, traces)
			}

			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(operation).EndedAt != "" })
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got, want := i.web.containersOf(created.ID), containers+test.containers; got != want {
				t.Errorf("once the server was back, the app had %d containers, want %d", got, want)
			}
			if got := i.web.downloads(); got != downloads {
				t.Errorf("the machine downloaded images %d times, want still %d", got, downloads)
			}
			i.checkEndedOnce(operation)
		})
	}
}

// leavesARestart interrupts a restart between its record, which says that it began to stop
// the app, and systemd. The app runs again since the machine started.
func (i *interruption) leavesARestart(id string) (operation string) {
	i.t.Helper()
	release := i.web.makesSystemd("stops-held")
	started := readJSON[appOperation](i.admin, "app", "restart", "blog/web", "--no-wait")
	waitUntil(i.t, "systemd is asked to stop the app", func() bool { return i.web.systemd().makesWait("stops-held") })
	i.web.waitForRecord(started.ID, `"stopping"`)
	i.stopsBothSides()
	i.web.restartsMachine(release)
	if state := i.web.systemd().appState(appPrefix + id); state.Active != "active" {
		i.t.Fatalf("after the machine restarted, the app is %+v, want it to run", state)
	}
	return started.ID
}

func (i *interruption) leavesAChangeOfARemovedApp(string) (operation string) {
	i.t.Helper()
	started, release := i.changesUntil("starts-held", "--variable", "A=2")
	backup := i.web.backUpAgent()
	release()
	waitUntil(i.t, "the change ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
	i.admin.changed("remove", "blog/web")
	i.restoresAgent(backup)
	i.server.stop()
	return started.ID
}

func (i *interruption) leavesACancelledDownload(string) (operation string) {
	i.t.Helper()
	release := i.web.holdsDownloads()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	i.admin.waitForStep(started.ID, "downloading")
	if r := i.admin.cancel(started.ID); r.exitCode != 0 {
		i.t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	i.stopsBothSides()
	release()
	return started.ID
}

// leavesAChangeThatEnded leaves its result only on the machine.
func (i *interruption) leavesAChangeThatEnded(string) (operation string) {
	i.t.Helper()
	started, release := i.changesUntil("checks-held", "--variable", "A=2")
	i.server.stop()
	release()
	i.web.waitForRecord(started.ID, `"outcome"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	return started.ID
}
