package test

import (
	"slices"
	"strings"
	"testing"
)

// passesChecksOfOthers makes every health check pass, except for the ones of the app
// with an ID.
func (c *computer) passesChecksOfOthers(id string) {
	c.t.Helper()
	c.checksAppsWith(`[ "$3" != ` + appPrefix + id + ` ]`)
}

// waiting is the app blog/web, which waits for blog/db.
type waiting struct {
	*interruption
	db, web    app
	containers int // that the app had until now
	unit       string
}

// startsWaiting creates blog/db with these arguments, and blog/web too unless the action
// creates it. The action can then begin.
func startsWaiting(t *testing.T, action, until string, args ...string) *waiting {
	t.Helper()
	w := &waiting{interruption: startsInterruption(t)}
	w.interruption.web.checksAppsWith("true")
	w.db = w.admin.createdApp("blog/db", append([]string{"--health-cmd", "ready"}, args...)...)
	if action == "create" {
		return w
	}
	w.web = w.admin.createdApp("blog/web", "--depends-on", "db="+until)
	if action == "start" {
		w.admin.changed("stop", "blog/web")
	}
	w.containers, w.unit = w.machine().containersOf(w.web.ID), w.machine().unitOfApp(w.web.ID)
	return w
}

func (w *waiting) machine() *computer { return w.interruption.web }

// begins starts an action on blog/web.
func (w *waiting) begins(action, until string) appOperation {
	w.t.Helper()
	args := append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)
	if action == "create" {
		args = append(args, "--image", "nginx:1.29", "--depends-on", "db="+until)
	}
	return readJSON[appOperation](w.admin, args...)
}

// ends waits until an operation ends, and returns it.
func (w *waiting) ends(id string) appOperation {
	w.t.Helper()
	waitUntil(w.t, "the operation ends", func() bool { return w.admin.operation(id).EndedAt != "" })
	return w.admin.operation(id)
}

// checkUntouched fails the test if the app is not as it was before an action.
func (w *waiting) checkUntouched(action string) {
	w.t.Helper()
	if action == "create" {
		if apps := w.admin.apps(); len(apps) != 1 {
			w.t.Errorf("there are %d apps, want only blog/db", len(apps))
		}
		return
	}
	if got := w.machine().containersOf(w.web.ID); got != w.containers {
		w.t.Errorf("the app got %d containers more, want none", got-w.containers)
	}
	if got := w.machine().unitOfApp(w.web.ID); got != w.unit {
		w.t.Errorf("the unit is\n%s\nwant it as it was:\n%s", got, w.unit)
	}
	state := "running"
	if action == "start" {
		state = "stopped"
	}
	now := w.admin.appNow()
	if now.State != state {
		w.t.Errorf("the app is %s, want %s", now.State, state)
	}
	if *now.Revision != *w.web.Revision {
		w.t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *w.web.Revision)
	}
}

// waitingSteps are the steps of each action when it had to wait.
var waitingSteps = map[string][]string{
	"create":  {"downloading", "waiting", "starting", "checking"},
	"start":   {"waiting", "starting", "checking"},
	"restart": {"waiting", "stopping", "starting", "checking"},
	"apply":   {"waiting", "stopping", "starting", "checking"},
	"change":  {"downloading", "waiting", "stopping", "starting", "checking"},
}

func TestAppWaitsForOneThatIsStarting(t *testing.T) {
	t.Parallel()
	for action, steps := range waitingSteps {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
			w.machine().passesChecksOfOthers(w.db.ID)
			restart := readJSON[appOperation](w.admin, "app", "restart", "blog/db", "--no-wait")
			w.admin.waitForStep(restart.ID, "checking")

			started := w.begins(action, "healthy")
			w.admin.waitForStep(started.ID, "waiting")
			if action != "create" && w.machine().containersOf(w.web.ID) != w.containers {
				t.Error("the app started before the one that it waits for was healthy")
			}
			w.machine().checksAppsWith("true")
			o := w.ends(started.ID)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if !slices.Equal(o.steps(), steps) {
				t.Errorf("the steps are %q, want %q", o.steps(), steps)
			}
			if state := w.admin.appNow().State; state != "running" {
				t.Errorf("the app is %s, want running", state)
			}
		})
	}
}

func TestAppWaitsForOneThatIsBeingCreated(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsStarts()
	db := readJSON[appOperation](admin, "app", "create", "blog/db", "--image", "nginx:1.29", "--no-wait")
	admin.waitForStep(db.ID, "starting")
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "db", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	release()

	r := admin.nori("", "operation", "watch", started.ID)
	if r.exitCode != 0 {
		t.Fatalf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Waiting for the apps that it depends on: db (started)\n"; !strings.Contains(r.stderr, want) {
		t.Errorf("operation watch showed the progress %q, want it to have %q", r.stderr, want)
	}
}

func TestNothingChangesIfADependencyDoesNotGetThere(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		until     string
		meanwhile func(w *waiting)
		reason    string
		state     string // of the dependency, which nobody starts
	}{
		"because it is stopped": {
			"started", func(w *waiting) { w.admin.changed("stop", "blog/db") },
			"it depends on blog/db, which does not run, and nothing starts it. To start it: nori app start blog/db", "stopped",
		},
		"because it is never healthy": {
			"healthy", func(w *waiting) { w.machine().passesChecksOfOthers(w.db.ID) },
			"it depends on blog/db, whose health check did not pass within 3s. To see what that app wrote: nori app logs blog/db", "healthy",
		},
		"because it keeps failing": {
			"started", func(w *waiting) { w.machine().endsApp(w.db.ID, 2) },
			"it depends on blog/db, which did not start within 3s. It ended by itself 2 times, the last time with the exit code 1. To see what that app wrote: nori app logs blog/db", "restarting",
		},
	} {
		for action := range waitingSteps {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				w := startsWaiting(t, action, test.until)
				test.meanwhile(w)

				o := w.ends(w.begins(action, test.until).ID)
				if o.Result != "failed" {
					t.Errorf("the operation has %s, want failed", o.Result)
				}
				if o.Reason != test.reason {
					t.Errorf("the reason is %q, want %q", o.Reason, test.reason)
				}
				w.checkUntouched(action)
				if state := readJSON[app](w.admin, "app", "show", "blog/db").State; state != test.state {
					t.Errorf("the dependency is %s, want still %s", state, test.state)
				}
			})
		}
	}
}

func TestAppIsNotCreatedIfItsDependencyIsNot(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(`case "$5" in *broken*)
	until [ -e "$HOME/go-on" ]; do sleep 0.02; done
	echo "Error: manifest unknown" >&2
	exit 125 ;;
esac`)
	db := readJSON[appOperation](admin, "app", "create", "blog/db", "--image", "broken", "--no-wait")
	admin.waitForStep(db.ID, "downloading")
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "db", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	web.keepsFile("go-on", "")

	admin.waitForResult(started.ID, "failed")
	if reason, want := admin.operation(started.ID).Reason, "it depends on blog/db, which was not created"; reason != want {
		t.Errorf("the reason is %q, want %q", reason, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("there are the apps %+v, want none", apps)
	}
	if traces := web.traces(); len(traces) > 0 {
		t.Errorf("the machine still has %v", traces)
	}
}

// Only the machine learns whether an image has a health check, once it has the image.
func TestAppDoesNotWaitForAHealthThatNobodyChecks(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsStarts()
	db := readJSON[appOperation](admin, "app", "create", "blog/db", "--image", "nginx:1.29", "--no-wait")
	admin.waitForStep(db.ID, "starting")
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "db=healthy", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	release()

	admin.waitForResult(started.ID, "failed")
	want := "it waits until blog/db is healthy, and that app has no health check. Give it one, or wait only until it started"
	if reason := admin.operation(started.ID).Reason; reason != want {
		t.Errorf("the reason is %q, want %q", reason, want)
	}
}

func TestAppDoesNotWaitForOneThatRunsUntilItIsReplaced(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "restart", "started")
	release := w.machine().holdsDownloads()
	defer release()
	change := readJSON[appOperation](w.admin, "app", "change", "blog/db", "--variable", "A=1", "--no-wait")
	w.admin.waitForStep(change.ID, "downloading")

	o := w.ends(w.begins("restart", "started").ID)
	if o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if want := "waiting"; slices.Contains(o.steps(), want) {
		t.Errorf("the steps are %q, want them not to have %q", o.steps(), want)
	}
}

func TestStoppedAppIsChangedWithoutItsDependencies(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "start", "started")
	w.admin.changed("stop", "blog/db")
	w.admin.changed("apply", "blog/web")
	w.checkUntouched("start") // so systemd still knows which app starts first
	w.admin.changed("change", "blog/web", "--variable", "A=1")
}

// The wait can take minutes, and the machine looked at the app before it.
func TestWaitingOperationLeavesWhatSomeoneWroteMeanwhile(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"start", "restart", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
			w.machine().passesChecksOfOthers(w.db.ID)
			started := w.begins(action, "healthy")
			w.admin.waitForStep(started.ID, "waiting")
			w.machine().editsUnit(w.web.ID, "RestartSec=1", "RestartSec=9")
			w.unit = w.machine().unitOfApp(w.web.ID)
			w.machine().checksAppsWith("true")

			o := w.ends(started.ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
			}
			if want := "the app is not as Nori recorded it, so nothing changed"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
			}
			w.checkUntouched(action)
			if got, want := kindsOf(w.admin.appNow().Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
				t.Errorf("the app has the drift %v, want %v", got, want)
			}
		})
	}
}

func TestAppThatRunsIsStartedWithoutItsDependencies(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "restart", "started")
	w.admin.changed("stop", "blog/db")
	w.admin.changed("start", "blog/web")
}

func TestDependencyLeavesTheAppsThatDependOnIt(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "restart", "healthy")
	for _, action := range []string{"restart", "change", "stop"} {
		w.admin.changed(action, "blog/db", argumentsOf[action]...)
		w.checkUntouched("restart")
	}
}

func TestWaitGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for action, steps := range waitingSteps {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
			w.machine().passesChecksOfOthers(w.db.ID)
			started := w.begins(action, "healthy")
			w.admin.waitForStep(started.ID, "waiting")
			kill(w.agent.cmd)
			<-w.agent.exited
			w.machine().checksAppsWith("true")
			w.machine().startAgent("agent")

			o := w.ends(started.ID)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if !slices.Equal(o.steps(), steps) {
				t.Errorf("the steps are %q, want %q", o.steps(), steps)
			}
		})
	}
}

// The container from before is gone by then, so the app has to come back.
func TestOperationThatWaitedDoesNotWaitAgain(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"restart", "change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "started")
			release := w.machine().holdsStarts()
			started := w.begins(action, "started")
			w.admin.waitForStep(started.ID, "starting")
			kill(w.agent.cmd)
			<-w.agent.exited
			w.machine().losesApp(w.db.ID)
			release()
			w.machine().startAgent("agent")

			if o := w.ends(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
		})
	}
}
