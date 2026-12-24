package test

import (
	"slices"
	"testing"
)

// cancelsWaiting cancels an operation that waits for another app, first with an access
// token that only operates, which is enough if the action needs no more.
func (i *interruption) cancelsWaiting(action string, started appOperation) {
	i.t.Helper()
	i.admin.waitForStep(started.ID, "waiting")
	operator := signedInWith(i.t, i.admin.createProjectToken("operator", "operate", "blog"), i.server)
	r, want := operator.cancel(started.ID), 0
	if action == "create" || action == "change" {
		want = exitDenied
	}
	if r.exitCode != want {
		i.t.Errorf("with operate, operation cancel exited with %d, want %d: %s", r.exitCode, want, r.stderr)
	}
	if want != 0 {
		if r := i.admin.cancel(started.ID); r.exitCode != 0 {
			i.t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
		}
	}
	o := i.admin.operation(started.ID)
	if o.Result != "cancelled" {
		i.t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if want := "starting"; slices.Contains(o.steps(), want) {
		i.t.Errorf("the steps are %q, want them not to have %q", o.steps(), want)
	}
}

func TestOperationThatWaitsForAJobIsCancelled(t *testing.T) {
	t.Parallel()
	for action := range waitingSteps {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			n := startsNeedingJob(t, action)
			running := n.runsJob()

			n.cancelsWaiting(action, n.begins(action))
			n.checkUntouched(action)
			n.machine().endsJob(running.AppID, 0)
			if o := n.admin.ended(running.ID); o.Result != "succeeded" {
				t.Errorf("the operation of the job has %s (%s), want succeeded", o.Result, o.Reason)
			}
			n.checkUntouched(action)
		})
	}
}

func TestJobThatWaitsForAnotherAppIsCancelledBeforeItRuns(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "create", "healthy", "--ready-timeout", "1m")
	ran := w.admin.createdApp("blog/migrate", "--job", "--depends-on", "db=healthy")
	w.machine().passesChecksOfOthers(w.db.ID)
	restart := readJSON[appOperation](w.admin, "app", "restart", "blog/db", "--no-wait")
	w.admin.waitForStep(restart.ID, "checking")

	w.cancelsWaiting("run", readJSON[appOperation](w.admin, "app", "run", "blog/migrate", "--no-wait"))
	now := w.admin.jobNow()
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
	if *now.LastRun != *ran.LastRun {
		t.Errorf("the job has the last run %+v, want %+v", *now.LastRun, *ran.LastRun)
	}
	stopped := readJSON[appOperation](w.admin, "app", "run", "blog/migrate", "--no-wait")
	w.admin.waitForStep(stopped.ID, "waiting")
	w.admin.changed("stop", "blog/migrate")
	if o := w.admin.operation(stopped.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if got := w.machine().containersOf(ran.ID); got != 1 {
		t.Errorf("the job had %d containers, want 1", got)
	}
}
