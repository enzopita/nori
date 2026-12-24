package test

import (
	"slices"
	"strings"
	"testing"
)

// Why an operation failed, if it is Podman itself.
const (
	endsDamaged  = "Podman reports database damage. See “If Podman reports database damage” in the Nori guide."
	endsUnlisted = "Podman could not list containers. Run nori doctor as nori on the machine that runs the app."
	endsUnclean  = "Nori could not finish cleaning up this operation."
	// endsUnanswered is for what Podman knows besides the containers.
	endsUnanswered = "no answer from Podman in time"
)

// checkFailedOnce checks that a command of nori app for blog/web failed only for a reason,
// which nori says after what became of the app. The audit log has the command twice from an
// entry on: when it was accepted, and how it ended.
func (c *computer) checkFailedOnce(command string, r result, start int, says, reason string) appOperation {
	c.t.Helper()
	refused := checkFailure(c.t, r, "failed")
	if want := says + ": " + reason; refused.Error != want {
		c.t.Errorf("printed %q, want %q", refused.Error, want)
	}
	failed := c.operation(refused.Operation)
	if failed.Reason != reason {
		c.t.Errorf("the operation failed because %q, want %q", failed.Reason, reason)
	}
	accepted := entry{User: "admin", AccessTokenName: "first", Action: command + "-app", Target: "blog/web", Operation: failed.ID, Result: "accepted"}
	ended := accepted
	ended.Result = "failed"
	checkEntries(c.t, c.auditLog()[start:], []entry{accepted, ended})
	return failed
}

func TestRestartThatPodmanCannotDoLeavesTheAppRunning(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer)
		reason string
	}{
		"because its database is damaged": {func(web *computer) { web.damagesPodman() }, endsDamaged},
		"because nothing works anymore":   {func(web *computer) { web.breaksPodman(saysDamagedLater) }, endsDamaged},
		"because a file is not readable":  {func(web *computer) { web.breaksPodman(saysDenied) }, endsUnlisted},
		"because of its configuration":    {func(web *computer) { web.breaksPodman(saysBadStorage) }, endsUnlisted},
		"because of something else":       {func(web *computer) { web.breaksPodman(saysPrivate) }, endsUnlisted},
		"because it does not answer":      {func(web *computer) { web.breaksPodmanFor(`ps\ *`, hangs) }, endsUnlisted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			unit, start := web.unitOfApp(created.ID), len(admin.auditLog())
			test.breaks(web)

			failed := admin.checkFailedOnce("restart", admin.change("restart", "blog/web", "--json"), start, "the app blog/web was not restarted", test.reason)
			if steps := failed.steps(); len(steps) != 0 {
				t.Errorf("the operation began %v, want nothing", steps)
			}
			if state := web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
				t.Errorf("the service of the app is %s, want active", state.Active)
			}
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			if now := admin.appNow(); *now.Revision != *created.Revision {
				t.Errorf("the app has the revision %+v, want %+v", now.Revision, created.Revision)
			}
		})
	}
}

// An operation that never ends is in the way of each later one on the app.
func TestOperationEndsBeforeItStopsTheAppIfPodmanDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		unanswered string // the commands of Podman
		action     string
		reason     string
		restarts   bool // whether the agent does, because it asks this only once
	}{
		"which containers there are":     {`ps\ --all\ --format\ json`, "change", endsUnlisted, false},
		"nor which secrets are left":     {`ps\ --all\ --format\ json|secret\ ls\ *`, "change", endsUnlisted + " " + endsUnclean, false},
		"which networks there are":       {`network\ ls\ *`, "apply", endsUnanswered, false},
		"which volumes there are":        {`volume\ ls\ *`, "apply", endsUnanswered, false},
		"in which folder it has volumes": {`info\ --format\ \{\{.Store.VolumePath\}\}`, "apply", "cannot find out where Podman keeps the volumes: " + endsUnanswered, false},
		"what it can limit":              {`info\ --format\ json`, "change", "cannot find out which limits the machine can apply: " + endsUnanswered, false},
		"in which folder it has images":  {`info\ --format\ \{\{.Store.GraphRoot\}\}*`, "change", "cannot find out where Podman keeps its images: " + endsUnanswered, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			admin, web := i.admin, i.web
			created := admin.createdApp("blog/web", "--volume", "data:/data", "--cpus", "1")
			unit := web.unitOfApp(created.ID)
			if test.restarts {
				kill(i.agent.cmd)
				<-i.agent.exited
				web.startAgent("agent")
			}
			repair := web.breaksPodmanFor(test.unanswered, hangs)

			refused := checkFailure(t, admin.change(test.action, "blog/web", append([]string{"--json"}, argumentsOf[test.action]...)...), "failed")
			if got := admin.operation(refused.Operation).Reason; got != test.reason {
				t.Errorf("the operation failed because %q, want %q", got, test.reason)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			if state := web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
				t.Errorf("the service of the app is %s, want active", state.Active)
			}
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want only the first one", got)
			}

			repair()
			admin.changed(test.action, "blog/web", argumentsOf[test.action]...)
		})
	}
}

// Between a download that worked and its end, Podman could be busy, and all of the download
// would be for nothing.
func TestAgentAsksOnlyOnceWherePodmanKeepsItsImages(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.breaksPodmanFor(`info\ --format\ \{\{.Store.GraphRoot\}\}*`, hangs)

	admin.changed("change", "blog/web", "--image", "nginx:1.30")
	if got := web.downloads(); got != 2 {
		t.Errorf("the machine downloaded %d images, want one for each revision", got)
	}
}

func TestRestartChecksPodmanAfterItWaited(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db")
	created := admin.createdApp("blog/web", "--depends-on", "db")
	release := web.holdsStarts()
	db := readJSON[appOperation](admin, "app", "restart", "blog/db", "--no-wait")
	admin.waitForStep(db.ID, "starting")
	started := readJSON[appOperation](admin, "app", "restart", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	web.breaksPodmanFor(`ps\ *`, failsWith(saysDamaged, 125))
	release()

	failed := admin.ended(started.ID)
	if failed.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", failed.Result, failed.Reason)
	}
	if failed.Reason != endsDamaged {
		t.Errorf("the reason is %q, want %q", failed.Reason, endsDamaged)
	}
	if steps := failed.steps(); !slices.Equal(steps, []string{"waiting"}) {
		t.Errorf("the operation began %v, want only waiting", steps)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
}

// The app is stopped or about to be, so another check would only leave it like that.
func TestStartThatBeganDoesNotCheckPodmanAgain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ action, held string }{
		"a restart that stops the app": {"restart", "stops-held"},
		"a restart that starts it":     {"restart", "starts-held"},
		"a start":                      {"start", "starts-held"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			if test.action == "start" {
				i.admin.changed("stop", "blog/web")
			}
			release := i.web.makesSystemd(test.held)
			started := readJSON[appOperation](i.admin, "app", test.action, "blog/web", "--no-wait")
			waitUntil(t, "systemd is asked", func() bool { return i.web.systemd().makesWait(test.held) })
			i.web.breaksPodmanFor(`ps\ --all\ --quiet|image\ inspect\ *`, failsWith(saysDamaged, 125))
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.startAgent("agent")

			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.containersOf(created.ID); got != 2 {
				t.Errorf("the app had %d containers, want the one from before and one more", got)
			}
		})
	}
}

func TestAppIsStoppedWhilePodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(web *computer){
		"because its database is damaged": func(web *computer) { web.damagesPodman() },
		"because nothing works anymore":   func(web *computer) { web.breaksPodman(saysDamagedLater) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			breaks(web)

			admin.changed("stop", "blog/web")
			if state := web.systemd().appState(appPrefix + created.ID); state != stoppedApp {
				t.Errorf("the service of the app is %+v, want it stopped", state)
			}
			if web.startsWithMachine(created.ID) {
				t.Error("the app starts with the machine")
			}
			now := admin.appNow()
			if now.State != "stopped" {
				t.Errorf("the app is %s, want stopped", now.State)
			}
			if now.Reason != "" {
				t.Errorf("the app has the reason %q, want none", now.Reason)
			}
		})
	}
}

func TestJobIsStoppedWhilePodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	started, _ := admin.startsJobWith(web, "run")
	web.damagesPodman()

	admin.changed("stop", "blog/migrate")
	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if state := web.systemd().appState(appPrefix + started.AppID); state != stoppedApp {
		t.Errorf("the service of the job is %+v, want it stopped", state)
	}
}

func TestCreationSaysOnceWhyPodmanFailed(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer)
		reason string
	}{
		"while other apps run": {func(web *computer) { web.damagesPodman() }, endsDamaged},
		"once the machine started again": {
			func(web *computer) { web.breaksPodman(saysDamagedLater) }, endsDamaged + " " + endsUnclean,
		},
		"because a file is not readable": {func(web *computer) { web.breaksPodman(saysDenied) }, endsUnlisted + " " + endsUnclean},
		"because a folder is not there":  {func(web *computer) { web.breaksPodman(saysNoFolder) }, endsUnlisted + " " + endsUnclean},
		"because of its configuration":   {func(web *computer) { web.breaksPodman(saysBadStorage) }, endsUnlisted + " " + endsUnclean},
		"because of something else":      {func(web *computer) { web.breaksPodman(saysPrivate) }, endsUnlisted + " " + endsUnclean},
		"during the download": {
			func(web *computer) { web.breaksPodmanFor(`*\ pull\ *|ps\ *`, failsWith(saysDamaged, 125)) }, endsDamaged,
		},
		"during the download, because of a file": {
			func(web *computer) { web.breaksPodmanFor(`*\ pull\ *|ps\ *`, failsWith(saysDenied, 125)) }, endsUnlisted,
		},
		"as it reads the image": {
			func(web *computer) { web.breaksPodmanFor(`image\ inspect\ *`, failsWith(saysDamaged, 125)) }, endsDamaged,
		},
		"as it gets a volume": {
			func(web *computer) { web.breaksPodmanFor(`volume\ create\ *`, failsWith(saysDamaged, 125)) }, endsDamaged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			start := len(admin.auditLog())
			test.breaks(web)

			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--variable", "A=x\uffff", "--volume", "data:/data", "--json")
			admin.checkFailedOnce("create", r, start, "the app blog/web was not created", test.reason)
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if left := append(web.traces(), web.keptVolumes()...); len(left) != 0 {
				t.Errorf("the machine has %v, want nothing", left)
			}
		})
	}
}

func TestReplacementThatPodmanCannotDoLeavesTheAppRunning(t *testing.T) {
	t.Parallel()
	for action, says := range map[string]string{
		"change":       "the app blog/web was not changed, and is as it was",
		"update-image": "the app blog/web was not changed, and is as it was",
		"apply":        "the app blog/web was not applied again",
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			unit, start := web.unitOfApp(created.ID), len(admin.auditLog())
			web.damagesPodman()

			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			failed := admin.checkFailedOnce(action, r, start, says, endsDamaged)
			if steps := failed.steps(); slices.Contains(steps, "stopping") {
				t.Errorf("the operation began %v, want it not to stop the app", steps)
			}
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
		})
	}
}

// onceStopped is a script that does something only while an app has no container, which is
// from the moment that systemd stopped it until it starts again.
func onceStopped(appID, script string) string {
	return "[ -e \"$HOME/unit-in-container-" + appPrefix + appID + "\" ] || {\n" + script + "\n}"
}

// Nothing else would start the app again: systemd does not, after someone stopped it.
func TestAppStartsAgainIfPodmanFailsOnceItIsStopped(t *testing.T) {
	t.Parallel()
	restarts := func(admin *computer) result { return admin.change("restart", "blog/web") }
	for name, test := range map[string]struct {
		does   func(admin *computer) result
		script string
		value  string // of the secret, which the app then has
	}{
		"while a secret is replaced": {func(admin *computer) result { return admin.replaceSecret("PASSWORD", newSecretValue) }, failsWith(saysDamaged, 125), newSecretValue},
		"while it is applied again":  {func(admin *computer) result { return admin.change("apply", "blog/web") }, failsWith(saysDamaged, 125), secretValue},
		"while it is only restarted": {restarts, failsWith(saysDamaged, 125), secretValue},
		"because it does not answer": {restarts, hangs, secretValue},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			web.breaksPodmanFor(`ps\ *`, onceStopped(created.ID, test.script))

			if r := test.does(admin); r.exitCode != 0 {
				t.Errorf("nori exited with %d, want 0: %s", r.exitCode, r.stderr)
			}
			if got := web.containersOf(created.ID); got != 2 {
				t.Errorf("the app had %d containers, want the one from before and one more", got)
			}
			if got := web.variablesInSecrets(created.ID)["A"]; got != test.value {
				t.Errorf("the app receives %q, want %q", got, test.value)
			}
			now := readJSON[outdatedApp](admin, "app", "show", "blog/web")
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
			if len(now.Outdated) != 0 {
				t.Errorf("the app has an older value of %q, want none", now.Outdated)
			}
		})
	}
}

// The agent is killed while systemd stops the app, so it never writes down that the app
// stopped. Once it is back, Podman cannot list the containers until the app starts.
func TestAppStartsAgainIfPodmanFailsAfterAnInterruption(t *testing.T) {
	t.Parallel()
	does := func(args ...string) func(i *interruption) string {
		return func(i *interruption) string {
			return readJSON[appOperation](i.admin, append([]string{"app"}, append(args, "--no-wait")...)...).ID
		}
	}
	for name, test := range map[string]struct {
		starts func(i *interruption) (operation string)
		value  string // of the secret, which the app then has
		waits  bool   // whether the agent waits for the server
	}{
		"while a secret is replaced": {
			func(i *interruption) string { return i.admin.startsReplacement().partOf("web") }, newSecretValue, false,
		},
		"while it is applied again":  {does("apply", "blog/web"), secretValue, false},
		"while it is only restarted": {does("restart", "blog/web"), secretValue, false},
		"while it is changed":        {does("change", "blog/web", "--variable", "B=1"), secretValue, false},
		"while it gets its next attempt at once": {func(i *interruption) string {
			i.web.endsApp(i.admin.appNow().ID, 1)
			return does("start", "blog/web")(i)
		}, secretValue, true},
	} {
		for server, isAway := range map[string]bool{"with the server": false, "without the server": true} {
			if isAway && test.waits {
				continue
			}
			t.Run(name+", "+server, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				i.admin.createSecret("blog/PASSWORD", secretValue)
				created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
				release := i.web.makesSystemd("stops-held")
				operation := test.starts(i)
				waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
				kill(i.agent.cmd)
				<-i.agent.exited
				if isAway {
					i.server.stop()
				}
				release()
				waitUntil(t, "the app stops", func() bool { return i.web.systemd().appState(appPrefix+created.ID) == stoppedApp })
				i.web.breaksPodmanFor(`ps\ *`, onceStopped(created.ID, failsWith("Error: database is locked", 125)))

				i.web.startAgentOffline()
				i.web.waitForRecord(operation, `"outcome"`)
				if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
					t.Errorf("the app is %+v, want it to run", state)
				}
				if isAway {
					i.admin.startServer("--data", i.data, "--listen", i.server.address)
				}
				i.web.waitForRecord(operation, `"closed":true`)
				if o := i.admin.operation(operation); o.Result != "succeeded" {
					t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
				}
				if got := i.web.containersOf(created.ID); got != 2 {
					t.Errorf("the app had %d containers, want the one from before and one more", got)
				}
				if got := i.web.variablesInSecrets(created.ID)["A"]; got != test.value {
					t.Errorf("the app receives %q, want %q", got, test.value)
				}
				if drift := i.admin.appNow().Drift; len(drift) != 0 {
					t.Errorf("the app has the drift %+v, want none", drift)
				}
			})
		}
	}
}

// Someone gave a container the name of the one of the app while the app was stopped and the
// agent was away. To start the app would remove that container.
func TestInterruptedReplacementLeavesAContainerOfSomeoneElse(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]func(i *interruption) (operation string){
		"of the value of a secret": func(i *interruption) string { return i.admin.startsReplacement().partOf("web") },
		"by the same revision": func(i *interruption) string {
			return readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			release := i.web.makesSystemd("stops-held")
			operation := starts(i)
			waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			waitUntil(t, "the app stops", func() bool { return i.web.systemd().appState(appPrefix+created.ID) == stoppedApp })
			i.web.podmanLists([]byte(`[{"Names":["` + appPrefix + created.ID + `"],"Image":"nginx","State":"running","Labels":null}]`))

			i.web.startAgent("agent")
			i.web.waitForRecord(operation, `"closed":true`)
			o := i.admin.operation(operation)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "the machine has the container " + appPrefix + created.ID + ", which Nori did not create"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
			}
			if got := i.web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want only the one from before", got)
			}
		})
	}
}

func TestChangeThatPodmanCannotDoIsCleanedUp(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--variable", "A=x\uffff")
	traces, start := web.traces(), len(admin.auditLog())
	web.breaksPodmanFor(`volume\ create\ *`, failsWith(saysDamaged, 125))

	r := admin.change("change", "blog/web", "--variable", "A=y\uffff", "--volume", "data:/data", "--json")
	admin.checkFailedOnce("change", r, start, "the app blog/web was not changed, and is as it was", endsDamaged)
	if got := web.traces(); !slices.Equal(got, traces) {
		t.Errorf("the machine has %v, want %v", got, traces)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
}

func TestChangeAndItsUndoingSayOnceWhyPodmanFailed(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	release := web.holdsStarts()
	started := readJSON[appOperation](admin, "app", "change", "blog/web", "--variable", "A=1", "--no-wait")
	waitUntil(t, "systemd is asked", func() bool { return web.systemd().makesWait("starts-held") })
	web.damagesPodman()
	release()

	failed := admin.ended(started.ID)
	if failed.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", failed.Result, failed.Reason)
	}
	if want := endsDamaged + " Going back did not work either."; failed.Reason != want {
		t.Errorf("the reason is %q, want %q", failed.Reason, want)
	}
	if steps := failed.steps(); !slices.Contains(steps, "going-back") {
		t.Errorf("the operation began %v, want it to go back too", steps)
	}
}

func TestFailedCleanupIsBesideAnotherReason(t *testing.T) {
	t.Parallel()
	const missing = "the image docker.io/library/nginx:1.29 does not exist. "
	for name, test := range map[string]struct{ said, reason string }{
		"because the database is damaged": {saysDamaged, missing + endsDamaged + " " + endsUnclean},
		"because of something else":       {saysOther, missing + "exit status 125: " + saysOther + ". " + endsUnclean},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			start := len(admin.auditLog())
			web.pullsWith(failsWith("Error: manifest unknown", 125))
			web.breaksPodmanFor(`secret\ ls\ *|volume\ ls\ *`, failsWith(test.said, 125))

			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
			admin.checkFailedOnce("create", r, start, "the app blog/web was not created", test.reason)
		})
	}
}

func TestRegistryThatSpeaksOfDamageIsNotBelieved(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(failsWith(saysDamaged, 125))

	refused := checkFailure(t, admin.createApp("blog/web", "--image", "nginx:1.29", "--json"), "failed", "Nori does not know why")
	if strings.Contains(refused.Error, "database") {
		t.Errorf("printed %q, which says that something is damaged", refused.Error)
	}
}

// Any command can be the first one that fails, also one that only this operation needs.
func TestNoFirstCommandOfACreationRepeatsWhatPodmanSays(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{
		"to read what the machine can limit":  `info\ --format\ json`,
		"to list the images":                  `image\ ls\ *`,
		"to read the image":                   `image\ inspect\ *`,
		"to create a secret":                  `secret\ create\ *`,
		"to list the networks":                `network\ ls\ *`,
		"to create the network":               `network\ create\ *`,
		"to find out where the volumes are":   `info\ --format\ \{\{.Store.VolumePath\}\}`,
		"to list the volumes":                 `volume\ ls\ *`,
		"to create a volume":                  `volume\ create\ *`,
		"to read the check of the container":  `container\ inspect\ *`,
		"to list the containers of this user": `ps\ --all\ --format\ json`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.breaksPodmanFor(first+`|ps\ --all\ --quiet`, failsWith(saysPrivate, 125))

			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--variable", "A=x\uffff", "--volume", "data:/data", "--memory", "64m", "--ready-timeout", "10s", "--json")
			refused := checkFailure(t, r, "failed", ": "+endsUnlisted)
			if strings.Contains(refused.Error, privateName) {
				t.Errorf("the error is %q, want it not to say %q", refused.Error, privateName)
			}
			if want := "exit status"; strings.Contains(refused.Error, want) {
				t.Errorf("the error is %q, want it not to say %q", refused.Error, want)
			}
		})
	}
}

func TestWaitDoesNotRepeatWhatPodmanSays(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ commands, reason string }{
		"if it can do nothing": {`container\ inspect\ *|ps\ --all\ --quiet`, endsUnlisted},
		"if only that fails": {`container\ inspect\ *`, "it depends on blog/db, which was not healthy within 3s: " + endsUncompared +
			" To see what that app wrote: nori app logs blog/db"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("true")
			i.admin.createdApp("blog/db", "--health-cmd", "true")
			i.web.breaksPodmanFor(test.commands, failsWith(saysPrivate, 125))

			r := i.admin.createApp("blog/web", "--image", "nginx:1.29", "--depends-on", "db=healthy", "--json")
			refused := checkFailure(t, r, "failed")
			if want := "the app blog/web was not created: " + test.reason; refused.Error != want {
				t.Errorf("printed %q, want %q", refused.Error, want)
			}
			i.agent.waitForMessage(privateName)
		})
	}
}

func TestNoOperationRepeatsWhatPodmanSays(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/web", "--variable", "A="+asSecret("PASSWORD"))
	admin.changed("change", "blog/web", "--variable", "B=1")
	admin.createdApp("blog/old")
	admin.changed("stop", "blog/old")
	admin.createdApp("blog/migrate", "--job")
	admin.createdApp("blog/db", "--volume", "data:/data")
	admin.changed("remove", "blog/db")
	web.breaksPodman(saysPrivate)
	for _, args := range [][]string{ //nolint:paralleltest // the cases share a server
		{"app", "restart", "blog/web"},
		{"app", "change", "blog/web", "--variable", "C=1"},
		{"app", "update-image", "blog/web"},
		{"app", "go-back", "blog/web", "1"},
		{"app", "apply", "blog/web"},
		{"app", "start", "blog/old"},
		{"app", "run", "blog/migrate"},
		{"app", "change", "blog/migrate", "--variable", "A=1", "--run"},
		{"volume", "delete", "blog/data", "--yes"},
		{"secret", "replace", "blog/PASSWORD", "--yes"},
		{"app", "remove", "blog/old", "--yes"},
		{"project", "remove", "blog", "--yes", "--delete-volumes"},
	} {
		t.Run(strings.Join(args[:3], " "), func(t *testing.T) {
			admin := admin.in(t)
			r := admin.operateWith(newSecretValue, args...)
			if r.exitCode != exitNotDone {
				t.Errorf("exited with %d, want %d: %s%s", r.exitCode, exitNotDone, r.stdout, r.stderr)
			}
			if !strings.Contains(r.stdout+r.stderr, endsUnlisted) {
				t.Errorf("printed %q and %q, want one of them to say %q", r.stdout, r.stderr, endsUnlisted)
			}
			if strings.Contains(r.stdout+r.stderr, privateName) {
				t.Errorf("printed what Podman said: %s%s", r.stdout, r.stderr)
			}
		})
	}
}

func TestOperationOnTwoMachinesSaysWhyPodmanFailedOnEach(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createdApp("blog/web", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db")
	db.breaksPodman(saysDamagedLater)
	web.breaksPodman(saysDenied)

	refused := checkFailure(t, admin.removeProject("blog", "--yes", "--json"), "failed")
	want := "on db, " + strings.TrimSuffix(endsDamaged, ".") + "; on web, " + endsUnlisted
	if got := admin.operation(refused.Operation).Reason; got != want {
		t.Errorf("the operation failed because %q, want %q", got, want)
	}
}
