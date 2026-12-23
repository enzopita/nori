package test

import (
	"testing"
	"time"
)

// startsWaitingForTwo is startsWaiting for an action that also needs the job blog/migrate to
// end well. The job runs until the test ends it, so blog/db gets there first.
func startsWaitingForTwo(t *testing.T, action, until string) (w *waiting, job app, started appOperation) {
	t.Helper()
	w = startsWaiting(t, "create", until, "--ready-timeout", "1m") // the commands of the test take a while
	job = w.admin.createdApp("blog/migrate", "--job")
	w.web = w.admin.createdApp("blog/web", "--depends-on", "db="+until, "--depends-on", "migrate=ended-well")
	w.containers, w.unit = w.machine().containersOf(w.web.ID), w.machine().unitOfApp(w.web.ID)
	w.machine().holdsJobs()
	runs := readJSON[appOperation](w.admin, "app", "run", "blog/migrate", "--no-wait")
	w.admin.waitForStep(runs.ID, "running")
	started = w.begins(action, until)
	w.admin.waitForStep(started.ID, "waiting")
	return w, job, started
}

// checkDatabaseIsStopped fails the test unless an operation failed because blog/db does not
// run, and left the app as it was.
func (w *waiting) checkDatabaseIsStopped(action, id string) {
	w.t.Helper()
	o := w.ends(id)
	if o.Result != "failed" {
		w.t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "it depends on blog/db, which does not run, and nothing starts it. To start it: nori app start blog/db"; o.Reason != want {
		w.t.Errorf("the reason is %q, want %q", o.Reason, want)
	}
	w.checkUntouched(action)
}

func TestAppStaysAsItWasIfOneThatWasReadyStopsDuringTheWait(t *testing.T) {
	t.Parallel()
	for action, until := range map[string]string{"change": "healthy", "restart": "started"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w, job, started := startsWaitingForTwo(t, action, until)
			w.machine().asksSystemd("stop", w.db.ID)
			w.machine().endsJob(job.ID, 0)
			w.checkDatabaseIsStopped(action, started.ID)
		})
	}
}

func TestAppWaitsAgainForOneThatEndsDuringTheWait(t *testing.T) {
	t.Parallel()
	w, job, started := startsWaitingForTwo(t, "restart", "started")
	w.machine().endsApp(w.db.ID, 1)
	w.machine().endsJob(job.ID, 0)
	time.Sleep(2 * time.Second) // an app that does not wait again would start by then
	if got := w.machine().containersOf(w.web.ID); got != w.containers {
		t.Error("the app started again before the one that it depends on")
	}
	w.machine().startsAppAgain(w.db.ID, 1)
	if o := w.ends(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

// Until an operation stops its app, it can still leave it as it was.
func TestAppStaysAsItWasIfOneThatWasReadyStopsWhileTheAgentDoes(t *testing.T) {
	t.Parallel()
	const action = "change"
	w := startsWaiting(t, action, "started")
	release := w.machine().holdsVolumes()
	started := readJSON[appOperation](w.admin, "app", action, "blog/web", "--volume", "data:/data", "--no-wait")
	waitUntil(t, "the machine has the volume, which comes after the wait", func() bool { return len(w.machine().keptVolumes()) == 1 })
	kill(w.agent.cmd)
	<-w.agent.exited
	w.machine().asksSystemd("stop", w.db.ID)
	release()
	w.machine().startAgent("agent")

	w.checkDatabaseIsStopped(action, started.ID)
	if left := w.machine().keptVolumes(); len(left) != 0 {
		t.Errorf("the machine has the volumes %v, want none", left)
	}
}
