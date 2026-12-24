package test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// saysGoesOn is what an agent prints before it goes on with an operation without its server.
const saysGoesOn = "going on with an operation"

// checkWaitsForServer checks that an agent without its server does not go on with an
// operation. The agent begins what it does alone before it prints that it cannot connect.
func (i *interruption) checkWaitsForServer(agent *process, operation string) {
	i.t.Helper()
	agent.waitForMessage("cannot connect")
	if agent.said(saysGoesOn) {
		i.t.Errorf("without the server, the agent printed %q, want it to wait", agent.stderr.String())
		i.web.waitForRecord(operation, `"outcome"`) // so that the rest of the test sees what it did
	}
}

// The agent goes on alone only with a replacement that already interrupted an app. These
// are the operations that look like one, and the ones that the agent knows to be over.
func TestAgentAsksTheServerBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaves     func(i *interruption) appOperation // without an agent and a server
		result     string
		containers int // that the operation still gives to its app, once the server is back
	}{
		"with a restart that did not stop the app before the machine restarted": {(*interruption).leavesARestart, "succeeded", 1},
		"with a change whose app was removed since":                             {(*interruption).leavesAChangeOfARemovedApp, "succeeded", 0},
		"with a download that was cancelled":                                    {(*interruption).leavesACancelledDownload, "cancelled", 0},
		"with a change that ended":                                              {(*interruption).leavesAChangeThatEnded, "succeeded", 0},
		"with a job that ended":                                                 {(*interruption).leavesAJobThatEnded, "succeeded", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createdApp("blog/web")
			left := test.leaves(i)
			traces, containers, downloads := i.web.traces(), i.web.containersOf(left.AppID), i.web.downloads()

			i.checkWaitsForServer(i.web.startAgentOffline(), left.ID)
			if got := i.web.containersOf(left.AppID); got != containers {
				t.Errorf("without the server, the app had %d containers, want still %d", got, containers)
			}
			if got := i.web.traces(); !slices.Equal(got, traces) {
				t.Errorf("without the server, the machine has %v, want still %v", got, traces)
			}

			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(left.ID).EndedAt != "" })
			i.web.waitForRecord(left.ID, `"closed":true`)
			if o := i.admin.operation(left.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got, want := i.web.containersOf(left.AppID), containers+test.containers; got != want {
				t.Errorf("once the server was back, the app had %d containers, want %d", got, want)
			}
			if got := i.web.downloads(); got != downloads {
				t.Errorf("the machine downloaded images %d times, want still %d", got, downloads)
			}
			i.checkEndedOnce(left.ID)
		})
	}
}

// leavesARestart interrupts a restart between its record, which says that it began to stop
// the app, and systemd. The app runs again since the machine started.
func (i *interruption) leavesARestart() appOperation {
	i.t.Helper()
	release := i.web.makesSystemd("stops-held")
	started := readJSON[appOperation](i.admin, "app", "restart", "blog/web", "--no-wait")
	waitUntil(i.t, "systemd is asked to stop the app", func() bool { return i.web.systemd().makesWait("stops-held") })
	i.web.waitForRecord(started.ID, `"stopping"`)
	i.stopsBothSides()
	i.web.restartsMachine(release)
	if state := i.web.systemd().appState(appPrefix + started.AppID); state.Active != "active" {
		i.t.Fatalf("after the machine restarted, the app is %+v, want it to run", state)
	}
	return started
}

func (i *interruption) leavesAChangeOfARemovedApp() appOperation {
	i.t.Helper()
	started, release := i.changesUntil("starts-held", "--variable", "A=2")
	backup := i.web.backUpAgent()
	release()
	waitUntil(i.t, "the change ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
	i.admin.changed("remove", "blog/web")
	i.restoresAgent(backup)
	i.server.stop()
	return started
}

// leavesACancelledDownload stops the agent once it wrote down that the operation is cancelled,
// and before the operation ends: the agent lists the secrets first to undo a change.
func (i *interruption) leavesACancelledDownload() appOperation {
	i.t.Helper()
	release := i.web.holdsDownloads()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	i.admin.waitForStep(started.ID, "downloading")
	i.web.keepsFile("ls-secret-held", "")
	if r := i.admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
		i.t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	i.killsAgentWaitingFor("ls-secret")
	i.server.stop()
	release()
	return started
}

// leavesAChangeThatEnded leaves its result only on the machine.
func (i *interruption) leavesAChangeThatEnded() appOperation {
	i.t.Helper()
	started, release := i.changesUntil("checks-held", "--variable", "A=2")
	i.server.stop()
	release()
	i.web.waitForRecord(started.ID, `"outcome"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	return started
}

// leavesAJobThatEnded leaves its result only on the machine, which then started again and
// does not have the container anymore.
func (i *interruption) leavesAJobThatEnded() appOperation {
	i.t.Helper()
	i.web.holdsJobs()
	started := i.admin.startsJob()
	i.admin.waitForStep(started.ID, "running")
	i.server.stop()
	i.web.endsJob(started.AppID, 0)
	i.web.waitForRecord(started.ID, `"outcome"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.startsAgain(started.AppID)
	return started
}

// Someone stopped the app and changed how it runs while neither side did anything. The app
// would run what nobody asked Nori for.
func TestAgentAsksTheServerBeforeItRunsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	const edited = "its unit was changed"
	unit, unitAndContainer := []string{"unit-changed"}, []string{"unit-changed", "container-changed"}
	for name, test := range map[string]struct {
		leaves  func(i *interruption) (operation string)
		happens string   // one of driftOfApp
		drift   []string // once the server lets the operation go on
	}{
		"in a restart":                             {(*interruption).leavesAnUnreadyRestart, edited, unitAndContainer},
		"in a restart, with systemctl edit":        {(*interruption).leavesAnUnreadyRestart, "someone used systemctl edit", unit},
		"in a restart, with systemctl edit --full": {(*interruption).leavesAnUnreadyRestart, "someone used systemctl edit --full", unit},
		"in a restart, with a file for Quadlet":    {(*interruption).leavesAnUnreadyRestart, "someone added a file for Quadlet", unit},
		"in a change":                              {(*interruption).leavesAnUnreadyChange, edited, unit},
		"in a change that goes back":               {(*interruption).leavesAChangeThatGoesBack, edited, unitAndContainer},
		"while it was applied again":               {(*interruption).leavesAnUnreadyApply, edited, []string{}},
		"while the value of a secret was replaced": {(*interruption).leavesAnUnreadyReplacement, edited, []string{"unit-changed", "stopped"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			i.admin.createSecret("blog/PASSWORD", secretValue)
			created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "LEVEL=info", "-e", "A="+asSecret("PASSWORD"))
			i.web.checksAppsWith("exit 1")
			operation := test.leaves(i)
			i.stopsBothSides()
			i.web.asksSystemd("stop", created.ID)
			driftOfApp[test.happens](i.web, created.ID)
			i.web.checksAppsWith("")
			containers := i.web.containersOf(created.ID)

			i.checkWaitsForServer(i.web.startAgentOffline(), operation)
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("without the server, the app had %d containers, want still %d", got, containers)
			}
			if state := i.web.systemd().appState(appPrefix + created.ID); state != stoppedApp {
				t.Errorf("without the server, the app is %+v, want it stopped", state)
			}

			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			i.web.waitForRecord(operation, `"closed":true`)
			if got := kindsOf(i.admin.appNow().Drift); !slices.Equal(got, test.drift) {
				t.Errorf("once the server was back, the app has the drift %q, want %q", got, test.drift)
			}
		})
	}
}

// Someone stopped the app and changed a config file while neither side did anything. The unit
// names the file and says how Nori left it, so it is the same one as before.
func TestAgentAsksTheServerBeforeItRunsAChangedConfigFile(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaves func(i *interruption) (operation string)
		file   string // the content of the one that someone changes
	}{
		"in a restart":                             {(*interruption).leavesAnUnreadyRestart, "level=1"},
		"in a change":                              {(*interruption).leavesAChangeOfAFile, "level=2"},
		"in a change, to which it can go back":     {(*interruption).leavesAChangeOfAFile, "level=1"},
		"in a change that goes back":               {(*interruption).leavesAChangeThatGoesBack, "level=1"},
		"while it was applied again":               {(*interruption).leavesAnUnreadyApply, "level=1"},
		"while the value of a secret was replaced": {(*interruption).leavesAnUnreadyReplacement, "level=1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			i.admin.createSecret("blog/PASSWORD", secretValue)
			created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "A="+asSecret("PASSWORD"),
				"--file", i.admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
			i.web.checksAppsWith("exit 1")
			operation := test.leaves(i)
			i.stopsBothSides()
			i.web.asksSystemd("stop", created.ID)
			i.web.editsFileOfApp(created.ID, test.file, "level=9")
			i.web.checksAppsWith("")
			containers := i.web.containersOf(created.ID)

			i.checkWaitsForServer(i.web.startAgentOffline(), operation)
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("without the server, the app had %d containers, want still %d", got, containers)
			}
			if state := i.web.systemd().appState(appPrefix + created.ID); state != stoppedApp {
				t.Errorf("without the server, the app is %+v, want it stopped", state)
			}
		})
	}
}

// The app was applied while it was stopped, and someone made it run since. To repair that, the
// agent needs an order that still counts.
func TestAgentAsksTheServerBeforeItStopsAnApp(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	i.admin.changed("stop", "blog/web")
	i.web.keepsFile("ls-secret-held", "")
	operation := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	i.killsAgentWaitingFor("ls-secret")
	i.server.stop()
	i.web.writesUnit(created.ID, i.web.unitOfApp(created.ID)+"\n[Install]\nWantedBy=default.target\n")
	i.web.asksSystemd("start", created.ID)

	i.checkWaitsForServer(i.web.startAgentOffline(), operation)
	if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
		t.Errorf("without the server, the app is %+v, want it to run", state)
	}
	if !i.web.startsWithMachine(created.ID) {
		t.Error("without the server, the app does not start with the machine anymore")
	}
}

// editsFileOfApp changes the config files of an app that have a text, as a person would.
func (c *computer) editsFileOfApp(id, from, to string) {
	c.t.Helper()
	files, err := filepath.Glob(filepath.Join(c.home, ".local", "share", "nori-apps", id, "*", "1"))
	if err != nil {
		c.t.Fatal(err)
	}
	edited := 0
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			c.t.Fatal(err)
		}
		if string(content) != from {
			continue
		}
		if err := errors.Join(os.Remove(file), os.WriteFile(file, []byte(to), 0o444)); err != nil {
			c.t.Fatal(err)
		}
		edited++
	}
	if edited == 0 {
		c.t.Fatalf("none of the files %q has %q", files, from)
	}
}

// Someone changed the unit and told systemd, and then put the unit back and did not. systemd
// still has the change, and nothing on the disk says so.
func TestAgentAloneStartsTheUnitOnTheDisk(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "LEVEL=info")
	unit := i.web.unitOfApp(created.ID)
	i.web.checksAppsWith("exit 1")
	operation := i.leavesAnUnreadyRestart()
	i.stopsBothSides()
	i.web.asksSystemd("stop", created.ID)
	i.web.editsUnit(created.ID, "LEVEL=info", "LEVEL=debug")
	i.web.writes(i.web.unitPath(created.ID), unit)
	i.web.checksAppsWith("")

	i.web.startAgentOffline()
	i.checkEndsAlone(operation, created, "succeeded")
	if got := i.web.unitInContainer(created.ID); got != unit {
		t.Errorf("systemd started\n%s\nwant what the disk has:\n%s", got, unit)
	}
}

// unitInContainer returns the service from which systemd started the container that an app has.
func (c *computer) unitInContainer(id string) string {
	c.t.Helper()
	content, err := os.ReadFile(filepath.Join(c.home, "unit-in-container-"+appPrefix+id))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(content)
}

// The app stopped, and what replaced it is not ready yet.

func (i *interruption) leavesAnUnreadyRestart() string {
	i.t.Helper()
	return i.leavesUnready("restart")
}

func (i *interruption) leavesAnUnreadyChange() string {
	i.t.Helper()
	return i.leavesUnready("change", "--variable", "B=1")
}

func (i *interruption) leavesAnUnreadyApply() string {
	i.t.Helper()
	return i.leavesUnready("apply")
}

func (i *interruption) leavesUnready(action string, args ...string) string {
	i.t.Helper()
	started := readJSON[appOperation](i.admin, append([]string{"app", action, "blog/web", "--no-wait"}, args...)...)
	i.admin.waitForStep(started.ID, "checking")
	return started.ID
}

func (i *interruption) leavesAnUnreadyReplacement() string {
	i.t.Helper()
	started := i.admin.startsReplacement()
	i.admin.waitForPartOf(started.ID, "web", "checking")
	return started.partOf("web")
}

func (i *interruption) leavesAChangeThatGoesBack() string {
	i.t.Helper()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--ready-timeout", "", "--variable", "B=1", "--no-wait")
	i.web.waitForRecord(started.ID, `"tried_again"`)
	return started.ID
}

func (i *interruption) leavesAChangeOfAFile() string {
	i.t.Helper()
	return i.leavesUnready("change", "--file", i.admin.personFile("new.conf", "level=2", 0o600)+":/etc/x.conf")
}
