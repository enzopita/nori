package test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// noVersionGiven is a download that the registry refuses once the test lets it go on.
const noVersionGiven = waitsToGoOn + "\necho 'Error: connection refused' >&2; exit 125"

// An operation can end without having given the app another container. What someone changed
// in the one from before, while the operation went on, is still there then, and the next
// operation must not replace it without a word.
func TestContainerThatSomeoneChangedDuringAnOperationThatLeftItIsNotReplaced(t *testing.T) {
	t.Parallel()
	const failing, passing = "exit 1", "exit 0"
	for name, test := range map[string]struct {
		prepare func(admin, web *computer)
		args    []string
		step    string                               // during which someone changes the container
		holds   func(web *computer) (release func()) // keeps the operation in that step
		result  string
	}{
		"a change that finds it after its download": {
			args: []string{"change", "blog/web", "--image", "nginx:1.30"}, step: "downloading",
			holds: (*computer).holdsDownloads, result: "failed",
		},
		"a change without its image": {
			args: []string{"change", "blog/web", "--image", "nginx:1.30"}, step: "downloading",
			holds:  func(web *computer) func() { web.pullsWith(noVersionGiven); return web.goesOn },
			result: "failed",
		},
		"an update to the image that it has": {
			args: []string{"update-image", "blog/web"}, step: "downloading",
			holds: (*computer).holdsDownloads, result: "succeeded",
		},
		"a change whose container does not stop": {
			args: []string{"change", "blog/web", "--variable", "A=2"}, step: "stopping",
			holds: failsToStop, result: "undone",
		},
		"a restart whose container does not stop": {
			args: []string{"restart", "blog/web"}, step: "stopping",
			holds: failsToStop, result: "failed",
		},
		"a stop that does not work": {
			args: []string{"stop", "blog/web"}, step: "stopping",
			holds: failsToStop, result: "failed",
		},
		"a start of an app that runs": {
			args: []string{"start", "blog/web"}, step: "checking",
			holds: func(web *computer) func() {
				web.checksAppsWith(failing)
				return func() { web.checksAppsWith(passing) }
			}, result: "succeeded",
		},
	} {
		t.Run("by "+name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith(passing)
			created := admin.createdApp("blog/web", "--health-cmd", "true")
			release := test.holds(web)
			started := readJSON[appOperation](admin, append([]string{"app", test.args[0], "--no-wait"}, test.args[1:]...)...)
			admin.waitForStep(started.ID, test.step)
			web.updatesContainer(created.ID)
			release()

			if o := admin.ended(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			admin.checkKeepsWhatSomeoneChanged(web, created.ID)
		})
	}
}

// The agent forgets nothing of the container from before while it does not run.
func TestContainerThatSomeoneChangedWhileTheAgentWasAwayIsNotReplaced(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	release := i.web.holdsDownloads()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	i.admin.waitForStep(started.ID, "downloading")
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.updatesContainer(created.ID)
	release()
	i.web.startAgent("agent")

	if o := i.admin.ended(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	i.admin.checkKeepsWhatSomeoneChanged(i.web, created.ID)
}

func TestContainerThatSomeoneChangedWhileItsRestartWaitedIsNotReplaced(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db")
	created := admin.createdApp("blog/web", "--depends-on", "db")
	release := web.holdsStarts()
	admin.nori("", "app", "restart", "blog/db", "--no-wait")
	started := readJSON[appOperation](admin, "app", "restart", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	web.updatesContainer(created.ID)
	release()

	if o := admin.ended(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	admin.checkKeepsWhatSomeoneChanged(web, created.ID)
}

func TestContainerThatSomeoneChangedDuringTheReplacementOfASecretIsNotReplaced(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	web.losesImages()
	web.pullsWith(noVersionGiven)
	started := admin.startsReplacement()
	admin.waitForPartOf(started.ID, "web", "downloading")
	web.updatesContainer(created.ID)
	web.goesOn()

	if o := admin.ended(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	admin.checkKeepsWhatSomeoneChanged(web, created.ID)
}

// While the agent is away, someone changes what the app runs with, and starts the app again.
// The operation then goes on with that container, which is not the one of the revision.
func TestContainerOfAUnitThatSomeoneChangedIsNotTheOneOfTheRevision(t *testing.T) {
	t.Parallel()
	editsUnit := func(web *computer, id string) (undo func()) {
		web.editsUnit(id, "LEVEL=info", "LEVEL=debug")
		return func() { web.editsUnit(id, "LEVEL=debug", "LEVEL=info") }
	}
	usesSystemctlEdit := func(web *computer, id string) (undo func()) {
		return web.addsToUnit(filepath.Join(web.systemd().units(), appPrefix+id+".service.d", "override.conf"), "[Service]\nMemoryMax=1G\n")
	}
	addsAFileForQuadlet := func(web *computer, id string) (undo func()) {
		return web.addsToUnit(filepath.Join(web.unitPath(id)+".d", "10-mine.conf"), "[Container]\nMemory=1g\n")
	}
	unit, container, both := []string{"unit-changed"}, []string{"container-changed"}, []string{"unit-changed", "container-changed"}
	for name, test := range map[string]struct {
		leaves  func(i *interruption) (operation string)
		changes func(web *computer, id string) (undo func())
		// drift is what nori shows once the operation ended, and undone once the unit is as nori
		// wrote it. Nori never saw a container of a unit that is new, so it has nothing to
		// compare with then.
		drift, undone []string
	}{
		"in a restart":                             {(*interruption).leavesAnUnreadyRestart, editsUnit, both, container},
		"in a restart, with systemctl edit":        {(*interruption).leavesAnUnreadyRestart, usesSystemctlEdit, both, container},
		"in a restart, with a file for Quadlet":    {(*interruption).leavesAnUnreadyRestart, addsAFileForQuadlet, both, container},
		"in a change that goes back":               {(*interruption).leavesAChangeThatGoesBack, editsUnit, both, container},
		"in a change":                              {(*interruption).leavesAnUnreadyChange, editsUnit, unit, nil},
		"while it was applied again":               {(*interruption).leavesAnUnreadyApply, editsUnit, unit, nil},
		"while the value of a secret was replaced": {(*interruption).leavesAnUnreadyReplacement, editsUnit, unit, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			i.admin.createSecret("blog/PASSWORD", secretValue)
			created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "LEVEL=info", "-e", "A="+asSecret("PASSWORD"))
			i.web.checksAppsWith("exit 1")
			operation := test.leaves(i)
			kill(i.agent.cmd)
			<-i.agent.exited
			undo := test.changes(i.web, created.ID)
			i.web.asksSystemd("stop", created.ID)
			i.web.asksSystemd("start", created.ID)
			i.web.updatesContainer(created.ID) // for the files that the stand-in for Quadlet does not read
			i.web.checksAppsWith("")

			i.web.startAgent("agent")
			i.web.waitForRecord(operation, `"closed":true`)
			if got := kindsOf(i.admin.appNow().Drift); !slices.Equal(got, test.drift) {
				t.Errorf("once the operation ended, the app has the drift %q, want %q", got, test.drift)
			}
			undo()
			if got := kindsOf(i.admin.appNow().Drift); !slices.Equal(got, test.undone) {
				t.Errorf("with the unit of nori again, the app has the drift %q, want %q", got, test.undone)
			}
			i.web.asksSystemd("stop", created.ID)
			i.web.asksSystemd("start", created.ID)
			if drift := i.admin.appNow().Drift; len(drift) != 0 {
				t.Errorf("with a container of that unit, the app has the drift %+v, want none", drift)
			}
		})
	}
}

// addsToUnit gives the machine a file that changes the unit of an app, as a person would.
func (c *computer) addsToUnit(path, content string) (undo func()) {
	c.t.Helper()
	c.writes(path, content)
	c.reloads()
	return func() {
		c.t.Helper()
		if err := os.Remove(path); err != nil {
			c.t.Fatal(err)
		}
		c.reloads()
	}
}

// failsToStop makes systemd not stop any app, once the test lets it answer.
func failsToStop(web *computer) (release func()) {
	web.makesSystemd("stops-fail")
	return web.makesSystemd("stops-held")
}

// checkKeepsWhatSomeoneChanged checks that nori shows what updatesContainer did to the first
// container of the app blog/web, and that it does not replace that one unless it is asked to.
func (c *computer) checkKeepsWhatSomeoneChanged(web *computer, id string) {
	c.t.Helper()
	drift := c.appNow().Drift
	if got := kindsOf(drift); !slices.Equal(got, []string{"container-changed"}) {
		c.t.Fatalf("the app has the drift %v, want its container to be different", got)
	}
	if got := drift[0].Options; !slices.Equal(got, []string{"Memory"}) {
		c.t.Errorf("the drift has the options %q, want Memory", got)
	}
	if r := c.change("change", "blog/web", "--variable", "B=1"); r.exitCode != exitConflict {
		c.t.Errorf("the next change exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if got := web.containersOf(id); got != 1 {
		c.t.Errorf("the app had %d containers, want only the one that someone changed", got)
	}
}
