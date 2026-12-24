package test

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// waitForReason waits until an operation says why it does not go on, and checks that it did
// not end because of that.
func (c *computer) waitForReason(operation, reason string) {
	c.t.Helper()
	waitUntil(c.t, "the operation says "+reason, func() bool { return strings.Contains(c.operation(operation).Reason, reason) })
	if o := c.operation(operation); o.Result != "running" {
		c.t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
}

// hidesUnits makes the machine refuse to read the units of its apps until the test calls undo.
func (c *computer) hidesUnits() (undo func()) {
	c.t.Helper()
	units, err := filepath.Glob(c.unitPath("*"))
	if err != nil {
		c.t.Fatal(err)
	}
	allow := func(mode os.FileMode) {
		c.t.Helper()
		for _, unit := range units {
			if err := os.Chmod(unit, mode); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	allow(0)
	c.t.Cleanup(func() { allow(0o600) })
	return func() { allow(0o600) }
}

// keepsRecordAsItIs makes the machine refuse to write down how far an operation is until the
// test calls undo.
func (c *computer) keepsRecordAsItIs(operation string) (undo func()) {
	c.t.Helper()
	allow := func(mode os.FileMode) {
		c.t.Helper()
		if err := os.Chmod(filepath.Dir(c.recordFile(operation)), mode); err != nil {
			c.t.Fatal(err)
		}
	}
	allow(0o500)
	c.t.Cleanup(func() { allow(0o700) })
	return func() { allow(0o700) }
}

// The app is stopped, and nothing but the operation starts it again.
func TestInterruptedOperationGoesOnOnceTheMachineAnswers(t *testing.T) {
	t.Parallel()
	const stops = "before the agent knew that the app stopped"
	starts := func(args ...string) func(i *interruption) string {
		return func(i *interruption) string {
			return readJSON[appOperation](i.admin, append([]string{"app"}, append(args, "--no-wait")...)...).ID
		}
	}
	applies, changes := starts("apply", "blog/web"), starts("change", "blog/web", "-e", "B=1")
	replaces := func(i *interruption) string { return i.admin.startsReplacement().partOf("web") }
	makesSystemd := func(behavior string) func(web *computer) (repair func()) {
		return func(web *computer) func() { return web.makesSystemd(behavior) }
	}
	const unread, unasked = "Failed to reload daemon", "Failed to get properties"
	for name, test := range map[string]struct {
		starts func(i *interruption) (operation string)
		breaks func(web *computer) (repair func())
		reason string
		edits  bool // whether someone edits the unit, which the operation then replaces
	}{
		"a replaced secret, and systemd reads no unit":          {replaces, makesSystemd("reloads-fail"), unread, false},
		"a replaced secret, and systemd does not say how it is": {replaces, makesSystemd("checks-fail"), unasked, false},
		"an apply, and systemd reads no unit":                   {applies, makesSystemd("reloads-fail"), unread, false},
		"an apply, and systemd does not say how it is":          {applies, makesSystemd("checks-fail"), unasked, false},
		"an apply, and nobody can write the unit":               {applies, (*computer).keepsUnitsAsTheyAre, "permission denied", true},
		"an apply, and Podman does not list the networks": {applies, func(web *computer) func() {
			return web.breaksPodmanFor(`network\ ls\ *`, failsWith("Error: database is locked", 125))
		}, "database is locked", true},
		"a replaced secret, and nobody can read the unit": {replaces, (*computer).hidesUnits, "cannot read the unit of the app", false},
		"an apply, and nobody can read the unit":          {applies, (*computer).hidesUnits, "cannot read the unit of the app", false},
		"a change, and systemd reads no unit":             {changes, makesSystemd("reloads-fail"), unread, false},
		"a change, and systemd does not say how it is":    {changes, makesSystemd("checks-fail"), unasked, false},
		"a change, and nobody can write the unit":         {changes, (*computer).keepsUnitsAsTheyAre, "permission denied", false},
		"a restart, and systemd does not say how it is": {
			starts("restart", "blog/web"), makesSystemd("checks-fail"), unasked, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			operation := stopsWhile[stops](i, created.ID, func() string { return test.starts(i) })
			if test.edits {
				i.web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")
			}
			repair := test.breaks(i.web)

			i.web.startAgent("agent")
			i.admin.waitForReason(operation, test.reason)
			repair()
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
		})
	}
}

// The backup is from before the agent knew that systemd had the unit, so it reserves again
// what the app has. By then, the app was stopped.
func TestRestoredAgentAppliesAnAppOncePodmanAnswers(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	reads, stops := i.web.makesSystemd("reloads-held"), i.web.makesSystemd("stops-held")
	operation := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	waitUntil(t, "systemd reads the units", func() bool { return i.web.systemd().makesWait("reloads-held") })
	backup := i.web.backUpAgent()
	reads()
	waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
	i.restoresAgent(backup)
	stops()
	waitUntil(t, "the app stops", func() bool { return i.web.systemd().appState(appPrefix+created.ID) == stoppedApp })
	repair := i.web.breaksPodmanFor(`network\ ls\ *`, failsWith("Error: database is locked", 125))

	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "database is locked")
	repair()
	i.web.waitForRecord(operation, `"closed":true`)
	if o := i.admin.operation(operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if now := i.admin.appNow(); now.State != "healthy" {
		t.Errorf("the app is %s, want healthy", now.State)
	}
}

// It is as late as while the operation did not wait.
func TestOperationThatWaitsForItsMachineIsTooLateToCancel(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	operation := stopsWhile["before the agent knew that the app stopped"](i, created.ID, func() string {
		return readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	})
	i.web.makesSystemd("reloads-fail")
	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "Failed to reload daemon")
	checkFailureSays(t, i.admin.nori("", "operation", "cancel", operation, "--json"), "too-late-to-cancel", "")
}

// Someone deleted the app from its machine, and to ask again does not bring it back.
func TestInterruptedRestartEndsWithoutAUnit(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ held, state string }{
		"before the agent knew that the app stopped": {"stops-held", "inactive"},
		"while the app started":                      {"starts-held", "active"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			release := i.web.makesSystemd(test.held)
			operation := readJSON[appOperation](i.admin, "app", "restart", "blog/web", "--no-wait").ID
			waitUntil(t, "systemd is asked", func() bool { return i.web.systemd().makesWait(test.held) })
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			waitUntil(t, "systemd does it", func() bool { return i.web.systemd().appState(appPrefix+created.ID).Active == test.state })
			i.web.asksSystemd("stop", created.ID)
			i.web.deletesUnit(created.ID)

			i.web.startAgent("agent")
			o := i.admin.ended(operation)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "cannot read the unit of the app"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
			}
		})
	}
}

// Whoever gives the app its unit again keeps every other app of the machine from getting one.
func TestAppThatDoesNotStopIsNotInTheWayOfOthers(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	operation := stopsWhile["while the new container was not ready"](i, created.ID, func() string {
		return readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	})
	i.web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")
	i.web.asksSystemd("start", created.ID)
	release := i.web.makesSystemd("stops-held")
	i.web.startAgent("agent")
	waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })

	i.admin.createdApp("blog/other")
	i.admin.waitForReason(operation, "the app did not stop in time")
	if unit := i.web.unitOfApp(created.ID); !strings.Contains(unit, "LEVEL=hunter2") {
		t.Errorf("until the app stops, its unit is\n%s\nwant what someone changed", unit)
	}
	release()
	i.web.waitForRecord(operation, `"closed":true`)
	if o := i.admin.operation(operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if now := i.admin.appNow(); len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}

// Whoever waits for the app, the secret or the project has them again, whatever the machine
// cannot do.
func TestInterruptedOperationEndsIfTheMachineNeverAnswers(t *testing.T) {
	t.Parallel()
	const stops = "before the agent knew that the app stopped"
	starts := func(args ...string) func(i *interruption) (operation, whole string) {
		return func(i *interruption) (operation, whole string) {
			operation = readJSON[appOperation](i.admin, append([]string{"app"}, append(args, "--no-wait")...)...).ID
			return operation, operation
		}
	}
	for name, test := range map[string]struct {
		starts func(i *interruption) (operation, whole string)
		says   string
	}{
		"an apply":  {starts("apply", "blog/web"), "is as Nori recorded it again, but did not become ready: the container does not start"},
		"a restart": {starts("restart", "blog/web"), "did not become ready: the container does not start"},
		"a change":  {starts("change", "blog/web", "-e", "B=1"), "Nori could not give it back the revision that it had"},
		"a replaced secret": {func(i *interruption) (operation, whole string) {
			started := i.admin.startsReplacement()
			return started.partOf("web"), started.ID
		}, "outdated. Nobody knows which value it has until someone applies it again: nori app apply blog/web"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			var whole string
			operation := stopsWhile[stops](i, created.ID, func() (operation string) {
				operation, whole = test.starts(i)
				return operation
			})
			repair := i.web.makesSystemd("starts-fail")

			i.web.startAgent("agent")
			i.admin.waitForReason(operation, "the container does not start")
			o := i.admin.ended(whole)
			if o.Result != "failed" {
				t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
			}
			if want := "the container does not start"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want the last one, %q", o.Reason, want)
			}
			said := i.admin.nori("", "operation", "watch", whole).stderr
			if !strings.Contains(said, test.says) {
				t.Errorf("operation watch printed\n%s\nwant it to say %q", said, test.says)
			}
			if not := "goes on starting it"; strings.Contains(said, not) { // systemd never took a start
				t.Errorf("operation watch printed\n%s\nwant it without %q", said, not)
			}

			repair()
			i.admin.changed("apply", "blog/web")
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("once it is applied again, the app is %s, want healthy", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("once it is applied again, the app has the drift %+v, want none", now.Drift)
			}
		})
	}
}

// The app has the unit with the new value, and only the note that it starts now is missing.
func TestReplacementThatNeverStartedTheAppDoesNotSayThatItHasTheOldValue(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	var whole string
	operation := stopsWhile["before the agent knew that the app stopped"](i, created.ID, func() string {
		started := i.admin.startsReplacement()
		whole = started.ID
		return started.partOf("web")
	})
	const installed = `"installed":true`
	record := i.web.record(operation)
	if !strings.Contains(record, installed) {
		t.Fatalf("the record is %s, want it to have %s", record, installed)
	}
	i.web.write(i.web.recordFile(operation), strings.Replace(record, installed, installed+`,"replaced":true`, 1), 0o600)
	repair := i.web.keepsRecordAsItIs(operation)

	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "permission denied")
	time.Sleep(stuckLimit + patience) // until only the result is left to write down
	repair()
	if o := i.admin.ended(whole); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	said := i.admin.nori("", "operation", "watch", whole).stderr
	if want := "outdated. Nobody knows which value it has until someone applies it again: nori app apply blog/web"; !strings.Contains(said, want) {
		t.Errorf("operation watch printed\n%s\nwant it to say %q", said, want)
	}
}

// Each time that it tries again, it writes down once more that it is too late to cancel, which
// is not a step that goes on.
func TestInterruptedChangeOfAStoppedAppEndsIfSystemdNeverReadsIt(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.hasEditableApp()
	i.admin.changed("stop", "blog/web")
	release := i.web.makesSystemd("reloads-held")
	operation := readJSON[appOperation](i.admin, "app", "change", "blog/web", "-e", "B=1", "--no-wait").ID
	waitUntil(t, "systemd reads the units", func() bool { return i.web.systemd().makesWait("reloads-held") })
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.makesSystemd("reloads-fail")
	release()

	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "Failed to reload daemon")
	if o := i.admin.ended(operation); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
}

// The change had its time, and going back is a step that goes on.
func TestChangeThatStaysStuckHasTheTimeAgainToGoBack(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	before := i.web.unitOfApp(created.ID)
	operation := stopsWhile["before the agent knew that the app stopped"](i, created.ID, func() string {
		return readJSON[appOperation](i.admin, "app", "change", "blog/web", "-e", "B=1", "--no-wait").ID
	})
	repair := i.web.makesSystemd("starts-fail")

	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "the container does not start")
	waitAtMost(t, stuckLimit+patience, "the change goes back", func() bool { return slices.Contains(i.admin.operation(operation).steps(), "going-back") })
	i.admin.waitForReason(operation, "the container does not start")
	repair()
	if o := i.admin.ended(operation); o.Result != "undone" {
		t.Errorf("the operation has %s (%s), want undone", o.Result, o.Reason)
	}
	if now := i.admin.appNow(); now.State != "healthy" {
		t.Errorf("the app is %s, want healthy", now.State)
	}
	if now := i.web.unitOfApp(created.ID); now != before {
		t.Errorf("the unit of the app is\n%s\nwant the one from before:\n%s", now, before)
	}
}

// The app takes long to become ready, and systemd does not say twice how it is. Nothing new is
// written down in between.
func TestOperationThatWentOnHasItsTimeAgain(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.hasEditableApp()
	i.web.checksAppsWith("exit 1")
	operation := readJSON[appOperation](i.admin, "app", "restart", "blog/web", "--no-wait").ID
	i.web.waitForRecord(operation, `"tried"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	repair := i.web.makesSystemd("checks-fail")
	i.web.startAgent("agent")
	i.admin.waitForReason(operation, "Failed to get properties")
	repair()
	waitUntil(t, "the operation says nothing of that anymore", func() bool { return i.admin.operation(operation).Reason == "" })
	time.Sleep(stuckLimit)

	repair = i.web.makesSystemd("checks-fail")
	i.admin.waitForReason(operation, "Failed to get properties")
	i.web.checksAppsWith("")
	repair()
	if o := i.admin.ended(operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

// createsWhileAway creates the app blog/web, which gets ready while its agent is away. That is
// for as long as the app had for it, unless away says how long.
func (i *interruption) createsWhileAway(away time.Duration, args ...string) appOperation {
	i.t.Helper()
	i.web.checksAppsWith("exit 1")
	started := i.admin.startsApp(append([]string{"--health-cmd", "true"}, args...)...)
	i.web.waitForRecord(started.ID, `"tried"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.checksAppsWith("")
	time.Sleep(cmp.Or(away, 3*time.Second))
	return started
}

// The app runs, and a creation that ended would stop it.
func TestInterruptedCreationGoesOnOncePodmanCanCheckTheApp(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ commands, script string }{
		"it does not describe the container": {`container\ inspect\ *`, failsWith(saysOther, 125)},
		"it does not run the health check":   {`healthcheck\ run\ *`, failsWith(saysOther, 125)},
	} {
		for when, restarts := range map[string]int{"": 0, ", after the app ended by itself once": 1} {
			t.Run(name+when, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				started := i.createsWhileAway(0)
				repair := i.web.breaksPodmanFor(test.commands, test.script)
				if restarts > 0 {
					i.web.startsAppAgain(started.AppID, restarts)
				}

				i.web.startAgent("agent")
				i.admin.waitForReason(started.ID, endsUncompared)
				repair()
				if o := i.admin.ended(started.ID); o.Result != "succeeded" {
					t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
				}
				if now := i.admin.appNow(); now.State != "healthy" {
					t.Errorf("the app is %s, want healthy", now.State)
				}
			})
		}
	}
}

// Nori gives up on the check that hangs, and the next one passes.
func TestInterruptedCreationGoesOnAfterAHealthCheckThatHangs(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]int{"of an app that ran all the time": 0, "of an app that ended by itself once": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			started := i.createsWhileAway(0, "--health-timeout", "1s")
			i.web.breaksPodmanFor(`healthcheck\ run\ *`, `mkdir "$HOME/hung" 2>/dev/null && `+hangs)
			if restarts > 0 {
				i.web.startsAppAgain(started.AppID, restarts)
			}

			i.web.startAgent("agent")
			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if now := i.admin.appNow(); now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
		})
	}
}

// Podman has no container to check then, which says that the app is not ready.
func TestInterruptedCreationEndsIfTheAppEndsWhilePodmanLooksAtIt(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	started := i.createsWhileAway(0)
	i.web.breaksPodmanFor(`container\ inspect\ *`, waitsToGoOn+"\n"+failsWith("Error: no such container", 125))
	asked := len(i.web.askedOfPodman())
	i.web.startAgent("agent")
	waitUntil(t, "Nori asks for the container", func() bool {
		return slices.ContainsFunc(i.web.askedOfPodman()[asked:], func(command string) bool { return strings.HasPrefix(command, "container inspect ") })
	})
	i.web.endsApp(started.AppID, 1)
	i.web.goesOn()

	i.web.waitForRecord(started.ID, `"closed":true`)
	if o := i.admin.operation(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
}

// The check takes longer than the 5 seconds that Podman has to answer anything else.
func TestInterruptedCreationWaitsForASlowHealthCheck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		away time.Duration
		args []string
	}{
		"that can take as long as someone chose":    {0, []string{"--health-timeout", "20s"}},
		"that can take as long as Podman gives it":  {0, nil},
		"which begins when the time is almost over": {8 * time.Second, []string{"--ready-timeout", "10s"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			started := i.createsWhileAway(test.away, test.args...)
			i.web.checksAppsWith("sleep 6")

			i.web.startAgent("agent")
			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if now := i.admin.appNow(); now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
		})
	}
}

func TestInterruptedCreationEndsIfTheHealthCheckRanAndFailed(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{
		"at once":                      "echo unhealthy\nexit 1",
		"because it took all its time": failsWith("Error: healthcheck command exceeded timeout of 30s", 125),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			operation := i.createsWhileAway(0).ID
			i.web.breaksPodmanFor(`healthcheck\ run\ *`, script)

			i.web.startAgent("agent")
			i.web.waitForRecord(operation, `"closed":true`)
			o := i.admin.operation(operation)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "its health check did not pass within 3s"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
			}
		})
	}
}

// The time of the app runs out while systemd does not say how it is, when the next check is due.
func TestCreationEndsWithWhatItsLastHealthCheckFound(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("exit 1")
	operation := admin.startsApp("--health-cmd", "true").ID
	waitUntil(t, "Podman runs the health check", func() bool {
		return slices.ContainsFunc(web.askedOfPodman(), func(command string) bool { return strings.HasPrefix(command, "healthcheck run ") })
	})
	release := web.makesSystemd("checks-held")
	waitUntil(t, "Nori asks how the app is", func() bool { return web.systemd().makesWait("checks-held") })
	time.Sleep(3 * time.Second)
	release()

	if o, want := admin.ended(operation), "its health check did not pass within 3s"; !strings.Contains(o.Reason, want) {
		t.Errorf("the operation has %s (%s), want it to say %q", o.Result, o.Reason, want)
	}
}

// The unit is as Nori wrote it, and nobody changed it.
func TestChangeOfAnAppWithAUnitThatNobodyCanReadIsNoDrift(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.hasEditableApp()
	release := i.web.holdsDownloads()
	operation := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait").ID
	i.admin.waitForStep(operation, "downloading")
	repair := i.web.hidesUnits()
	release()
	o := i.admin.ended(operation)
	repair()
	if want := "cannot read the unit of the app"; o.Result != "failed" || !strings.Contains(o.Reason, want) {
		t.Errorf("the operation has %s (%s), want failed, because of %q", o.Result, o.Reason, want)
	}
}

// Nothing interrupts the operation, and the machine fails right after systemd stopped the app.
func TestOperationThatStoppedTheAppStartsItOnceTheMachineAnswers(t *testing.T) {
	t.Parallel()
	starts := func(args ...string) func(i *interruption) string {
		return func(i *interruption) string {
			return readJSON[appOperation](i.admin, append([]string{"app"}, append(args, "--no-wait")...)...).ID
		}
	}
	applies, restarts := starts("apply", "blog/web"), starts("restart", "blog/web")
	replaces := func(i *interruption) string { return i.admin.startsReplacement().partOf("web") }
	makesSystemd := func(behavior string) func(web *computer, operation string) (repair func()) {
		return func(web *computer, _ string) func() { return web.makesSystemd(behavior) }
	}
	const unstarted, unasked, unwritten = "the container does not start", "Failed to get properties", "permission denied"
	for name, test := range map[string]struct {
		starts         func(i *interruption) (operation string)
		breaks         func(web *computer, operation string) (repair func())
		reason, result string
	}{
		"an apply, and systemd starts nothing":                   {applies, makesSystemd("starts-fail"), unstarted, "succeeded"},
		"an apply, and systemd does not say how the app is":      {applies, makesSystemd("checks-fail"), unasked, "succeeded"},
		"an apply, and nobody can write down how far it is":      {applies, (*computer).keepsRecordAsItIs, unwritten, "succeeded"},
		"a replaced secret, and systemd starts nothing":          {replaces, makesSystemd("starts-fail"), unstarted, "succeeded"},
		"a replaced secret, and nobody can write how far it is":  {replaces, (*computer).keepsRecordAsItIs, unwritten, "succeeded"},
		"a restart, and systemd starts nothing":                  {restarts, makesSystemd("starts-fail"), unstarted, "succeeded"},
		"a restart, and systemd does not say how the app is":     {restarts, makesSystemd("checks-fail"), unasked, "succeeded"},
		"a restart, and nobody can write down how far it is":     {restarts, (*computer).keepsRecordAsItIs, unwritten, "succeeded"},
		"a change, which goes back, and systemd starts nothing":  {starts("change", "blog/web", "-e", "B=1"), makesSystemd("starts-fail"), unstarted, "undone"},
		"a change that stays anyway, and systemd starts nothing": {starts("change", "blog/web", "-e", "B=1", "--stay-after-failure"), makesSystemd("starts-fail"), unstarted, "succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.hasEditableApp()
			release := i.web.makesSystemd("stops-held")
			operation := test.starts(i)
			waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
			repair := test.breaks(i.web, operation)
			release()

			i.admin.waitForReason(operation, test.reason)
			repair()
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
		})
	}
}

// What it could not write down does not count, so it goes on as if it had not done it.
func TestOperationThatCannotWriteDownWhatItDidStopsNoApp(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.hasEditableApp()
	release := i.web.makesSystemd("reloads-held")
	operation := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	waitUntil(t, "systemd reads the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
	repair := i.web.keepsRecordAsItIs(operation)
	release()

	waitUntil(t, "the agent says that it cannot write", func() bool { return strings.Contains(i.agent.stderr.String(), "permission denied") })
	repair()
	i.web.waitForRecord(operation, `"closed":true`)
	if o := i.admin.operation(operation); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if now := i.admin.appNow(); now.State != "healthy" {
		t.Errorf("the app is %s, want healthy", now.State)
	}
}
