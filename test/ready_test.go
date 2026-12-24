package test

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The nori of the tests gives an app 3 seconds to become ready, instead of 2 minutes.

func TestAppCanHaveMoreTimeToBecomeReady(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("exit 1")
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--health-cmd", "true", "--ready-timeout", "1m", "--no-wait")
	// The 3 seconds have room for 7 checks.
	waitUntil(t, "nori checks the app for more than 3 seconds", func() bool { return web.checks() > 8 })
	web.checksAppsWith("")
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if shown := admin.nori("", "app", "show", "blog/web").stdout; !strings.Contains(shown, "\nReady within: 1m\n") {
		t.Errorf("app show printed\n%s\nwant it to have the time of the app", shown)
	}
}

func TestTimeToBecomeReadyIsTheOneOfTheRevision(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		action, code, reason string
		args                 []string
	}{
		"when the app starts again": {"restart", "failed", "did not pass within 10s", nil},
		"when a change goes back": {
			"change", "failed", "did not pass within 3s. ",
			[]string{"--ready-timeout", ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("")
			admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "10s")
			web.checksAppsWith("exit 1")

			r := admin.change(test.action, "blog/web", append(test.args, "--json")...)
			refused := checkFailure(t, r, test.code, test.reason)
			if test.action == "change" && !strings.Contains(refused.Error, "Going back did not work either: its health check did not pass within 10s") {
				t.Errorf("printed %q, want it to say that the revision from before had its own 10 seconds", refused.Error)
			}
		})
	}
}

func TestTimeToBecomeReadyNeverStartsOver(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		action string
		args   []string
		checks int // after the agent is back
	}{
		"when a change goes on":  {"change", []string{"--variable", "BROKEN=1"}, 2}, // one of the new revision, and one of the one from before
		"when a restart goes on": {"restart", nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			i.admin.createdApp("blog/web", "--health-cmd", "true")
			i.web.checksAppsWith("exit 1")
			arguments := append([]string{"app", test.action, "blog/web", "--no-wait"}, test.args...)
			started := readJSON[appOperation](i.admin, arguments...)
			i.admin.waitForStep(started.ID, "checking")
			kill(i.agent.cmd)
			<-i.agent.exited
			checked := i.web.checks()
			time.Sleep(3 * time.Second) // all the time that the app has
			if test.action == "change" {
				i.web.checksAppsWith(`! grep -q BROKEN "$HOME/.config/containers/systemd/$3.container"`)
			}

			i.web.startAgent("agent")
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); !strings.Contains(o.Reason, "its health check did not pass within 3s") {
				t.Errorf("the operation has %s (%s), want it to say that the time passed", o.Result, o.Reason)
			}
			if got := i.web.checks() - checked; got != test.checks {
				t.Errorf("after the time passed, nori checked the app %d times, want %d", got, test.checks)
			}
		})
	}
}

// The agent is killed while the container of the app starts for the first time, and is back
// an hour later. Meanwhile, systemd goes on with the app, which has a minute to become ready.
func TestTimeToBecomeReadyGoesOnAfterAnInterruptionOfTheFirstStart(t *testing.T) {
	t.Parallel()
	const away = time.Hour
	since := map[string]func(i *interruption, id, operation string){
		"the app runs":                    func(i *interruption, id, _ string) { i.web.ranFor(id, away) },
		"the app ended and started again": func(i *interruption, id, _ string) { i.web.startsAppAgain(id, 3) },
		"the app waits to start again":    func(i *interruption, id, _ string) { i.web.endsApp(id, 3) },
		"the machine started again": func(i *interruption, id, operation string) {
			i.web.ranFor(id, 0)
			i.web.changesMade(operation, "boot", "another")
		},
	}
	for name, happens := range since {
		for action, want := range map[string]string{"change": "undone", "start": "failed"} {
			t.Run(name+", in a "+action, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				i.web.checksAppsWith("")
				created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m")
				if action == "start" {
					i.admin.changed("stop", "blog/web")
				}
				release := i.web.makesSystemd("starts-held")
				started := readJSON[appOperation](i.admin, append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)...)
				waitUntil(t, "systemd is asked to start the app", func() bool { return i.web.systemd().makesWait("starts-held") })
				kill(i.agent.cmd)
				<-i.agent.exited
				release()
				waitUntil(t, "systemd starts the app", func() bool { return i.web.systemd().appState(appPrefix+created.ID).Active == "active" })
				i.web.changesMade(started.ID, "began", time.Now().Add(-away).Format(time.RFC3339Nano))
				happens(i, created.ID, started.ID)

				// The revision from before works, and has a time of its own.
				check := "exit 1"
				if action == "change" {
					check = `! grep -q CHANGED "$HOME/.config/containers/systemd/$3.container"`
				}
				i.web.checksAppsWith(check)
				i.web.startAgent("agent")
				o := i.admin.ended(started.ID)
				if o.Result != want {
					t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, want)
				}
				if want := "within 1m"; !strings.Contains(o.Reason, want) {
					t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
				}
			})
		}
	}
}

// The agent is killed while the revision from before starts again, and is back after more than
// the 3 seconds that this revision has. Its first check fails then, and the next one passes.
func TestTimeToGoBackGoesOnAfterAnInterruptionOfItsFirstStart(t *testing.T) {
	t.Parallel()
	const check = `grep -q CHANGED "$HOME/.config/containers/systemd/$3.container" && exit 1
echo >>"$HOME/checks-of-before"
[ "$(wc -l <"$HOME/checks-of-before")" -gt 1 ]`
	runs := func(*computer, string) {}
	for name, test := range map[string]struct {
		held    string // what systemd waits with when the agent is killed
		starts  bool   // whether the app starts only after that time
		since   func(web *computer, id string)
		result  string
		reboots bool
	}{
		"and the app runs since":                     {"answers-held", false, runs, "failed", false},
		"and the app ended and started again":        {"answers-held", false, func(web *computer, id string) { web.startsAppAgain(id, 3) }, "failed", false},
		"and the app waits to start again":           {"answers-held", false, func(web *computer, id string) { web.endsApp(id, 3) }, "failed", false},
		"and the app took all that time to start":    {"starts-held", true, runs, "undone", false},
		"and the machine started again only at last": {"answers-held", false, runs, "undone", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			created := i.admin.createdApp("blog/web", "--health-cmd", "true")
			i.web.checksAppsWith(check)
			started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--variable", "CHANGED=1", "--no-wait")
			i.admin.waitForStep(started.ID, "checking")
			release := i.web.makesSystemd(test.held)
			waitUntil(t, "systemd is asked to start the app again", func() bool { return i.web.systemd().makesWait(test.held) })
			kill(i.agent.cmd)
			<-i.agent.exited
			const away = 3500 * time.Millisecond // more than the time that the app has
			if test.starts {
				time.Sleep(away)
			}
			release()
			waitUntil(t, "the app runs", func() bool { return i.web.systemd().appState(appPrefix+created.ID).Active == "active" })
			if !test.starts {
				time.Sleep(away)
			}
			test.since(i.web, created.ID)
			if test.reboots {
				i.web.restartsMachine(func() {})
			}

			i.web.startAgent("agent")
			o := i.admin.ended(started.ID)
			if o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if want := "Going back did not work either"; strings.Contains(o.Reason, want) != (test.result == "failed") {
				t.Errorf("the reason is %q, want it to say %q only if the operation failed", o.Reason, want)
			}
		})
	}
}

// systemd did not stop the container from before, which ran for an hour already. The time that
// it has to be ready counts from when nori goes back.
func TestAppThatNeverStoppedHasItsTimeWhenItsChangeGoesBack(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web", "--health-cmd", "true")
	i.web.ranFor(created.ID, time.Hour)
	i.web.checksAppsWith(`echo >>"$HOME/checks-of-before"
[ "$(wc -l <"$HOME/checks-of-before")" -gt 1 ]`)
	i.web.makesSystemd("stops-fail")
	release := i.web.holdsStarts()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--variable", "CHANGED=1", "--no-wait")
	waitUntil(t, "systemd is asked to start the app", func() bool { return i.web.systemd().makesWait("starts-held") })
	kill(i.agent.cmd)
	<-i.agent.exited
	release()

	i.web.startAgent("agent")
	if o := i.admin.ended(started.ID); o.Result != "undone" {
		t.Errorf("the operation has %s (%s), want undone", o.Result, o.Reason)
	}
	if got := i.web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want only the one from before", got)
	}
}

// Podman can take minutes to prepare the files of an image. The app has 3 seconds to become
// ready, and its container takes longer to start.
func TestFirstStartTakesNothingOfTheTimeToBecomeReady(t *testing.T) {
	t.Parallel()
	const passesSecond = `echo >>"$HOME/checks-of-new"
[ "$(wc -l <"$HOME/checks-of-new")" -gt 1 ]`
	for name, stops := range map[string]bool{"while the agent waits": false, "after the agent stopped meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			created := i.admin.createdApp("blog/web", "--health-cmd", "true")
			i.admin.changed("stop", "blog/web")
			containers := i.web.containersOf(created.ID)
			i.web.checksAppsWith(passesSecond)
			release := i.web.holdsStarts()
			started := readJSON[appOperation](i.admin, "app", "start", "blog/web", "--no-wait")
			waitUntil(t, "systemd is asked to start the app", func() bool { return i.web.systemd().makesWait("starts-held") })
			if stops {
				i.agent.stop()
			}
			time.Sleep(3500 * time.Millisecond) // more than the time that the app has
			release()
			if stops {
				i.web.startAgent("agent")
			}
			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.containersOf(created.ID) - containers; got != 1 {
				t.Errorf("the operation started %d containers, want 1", got)
			}
		})
	}
}

// systemd waits before it starts an app again, here for longer than the app has.
func TestWaitAfterTheFirstStartTakesTheTimeToBecomeReady(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	containers := web.containersOf(created.ID)
	web.failsToRunApps()
	release := web.holdsStarts()
	started := readJSON[appOperation](admin, "app", "start", "blog/web", "--no-wait")
	waitUntil(t, "systemd is asked to start the app", func() bool { return web.systemd().makesWait("starts-held") })
	time.Sleep(3500 * time.Millisecond) // more than the time that the app has
	release()
	failed := time.Now()

	o := admin.ended(started.ID)
	if took, want := time.Since(failed), 3*time.Second; took < want {
		t.Errorf("nori gave up %s after the first start failed, want it to wait for %s", took, want)
	}
	if want := "it did not run for 200ms in a row within 3s. It ended by itself once"; !strings.Contains(o.Reason, want) {
		t.Errorf("the operation has %s (%s), want it to say %q", o.Result, o.Reason, want)
	}
	if got := web.containersOf(created.ID) - containers; got != 1 {
		t.Errorf("the operation started %d containers, want 1", got)
	}
}

// systemd starts the container, and does not tell nori, which waits for that for as long as
// a first start can take.
func TestStartThatSystemdNeverAnswersIsNotWaitedForForEver(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		check, result string
		containers    int
	}{
		"and the app is ready":     {"", "succeeded", 1},
		"and the app is not ready": {`! grep -q CHANGED "$HOME/.config/containers/systemd/$3.container"`, "undone", 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("")
			created := admin.createdApp("blog/web", "--health-cmd", "true")
			containers := web.containersOf(created.ID)
			web.checksAppsWith(test.check)
			checked := web.checks()
			release := web.holdsAnswers()
			started := readJSON[appOperation](admin, "app", "change", "blog/web", "--variable", "CHANGED=1", "--no-wait")
			waitUntil(t, "systemd starts the app", func() bool { return web.systemd().makesWait("answers-held") })

			waitAtMost(t, startLimit+patience, "nori checks the app", func() bool {
				return slices.Contains(admin.operation(started.ID).steps(), "checking")
			})
			release()
			if o := admin.ended(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			// The 3 seconds have room for 7 checks, and the one from before passes the first one.
			if got := web.checks() - checked; got > 8 {
				t.Errorf("nori checked the app %d times, want what 3 seconds have room for", got)
			}
			if got := web.containersOf(created.ID) - containers; got != test.containers {
				t.Errorf("the operation started %d containers, want %d", got, test.containers)
			}
		})
	}
}

// The container is gone between two attempts, and that is no reason that a person can use.
func TestAppThatEndsBeforeItIsInspectedSaysHowItEnded(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.keepsFile("container-is-gone", "")
	started := readJSON[appOperation](admin, "app", "restart", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "checking") // before that, nori inspects it to look for drift
	asked := len(web.askedOfPodman())
	waitUntil(t, "nori inspects the container", func() bool {
		return slices.Contains(web.askedOfPodman()[asked:], "container inspect "+appPrefix+created.ID)
	})
	web.endsApp(created.ID, 1)

	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	const want = "it did not run for 200ms in a row within 3s. It ended by itself once, with the exit code 1."
	o := admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
}

func TestAppThatDoesNotGoBackStaysAtTheNewRevision(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--variable", "A=x\uffff")
	secrets := web.secretsOfPodman()
	web.failsToRunAppsWith("BROKEN=1")

	r := admin.change("change", "blog/web", "--variable", "BROKEN=1", "--stay-after-failure", "--json")
	refused := checkFailure(t, r, "failed", "the app blog/web did not become ready with the revision 2, and stays at it", "It ended by itself")
	o := admin.operation(refused.Operation)
	if want := "going-back"; slices.Contains(o.steps(), want) {
		t.Errorf("the steps are %q, want them not to have %q", o.steps(), want)
	}
	if o.Made != 2 {
		t.Errorf("the operation made the revision %d, want 2", o.Made)
	}
	now := admin.appNow()
	if now.State != "restarting" {
		t.Errorf("the app is %s, want restarting", now.State)
	}
	if now.Revision.Number != 2 {
		t.Errorf("the app has the revision %d, want 2", now.Revision.Number)
	}
	if !now.Revision.Tried {
		t.Error("nobody tried the revision of the app")
	}
	if now.Revision.Ready {
		t.Error("the revision of the app is ready")
	}
	if !web.startsWithMachine(before.ID) {
		t.Error("the app does not start with its machine")
	}
	got := web.secretsOfPodman()
	if len(got) != 1 {
		t.Errorf("the machine has the secrets %q, want one", got)
	}
	if slices.Equal(got, secrets) {
		t.Errorf("the machine has the secrets %v of before, want only the one of the new revision", got)
	}

	// The option counts for the next change too, until someone takes it away.
	r = admin.change("change", "blog/web", "--variable", "BROKEN=1 and more", "--stay-after-failure=false", "--json")
	checkFailure(t, r, "failed", "Going back did not work either")
	if got := admin.appNow().Revision.Number; got != 2 {
		t.Errorf("the app has the revision %d, want the one from before, 2", got)
	}
}

func TestTimeToBecomeReadyThatIsNotValidIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for _, wrong := range []string{"2", "9s", "25h", "1m0.5s", "soon"} { //nolint:paralleltest // the cases share a server
		t.Run(wrong, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--ready-timeout", wrong, "--json")
			refused := parseFailure(t, r.stderr)
			if got, want := locationsOf(refused), []string{"body.document.ready_timeout"}; !slices.Equal(got, want) {
				t.Errorf("it blames %q, want %q", got, want)
			}
			if want := "from 10 seconds to 1 day"; !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say %q", refused.Error, want)
			}
		})
	}
}
