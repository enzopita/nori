package test

import (
	"slices"
	"testing"
)

// Until the apps that it waits for are there, an operation changed nothing, so a person can
// still take it back, also while its machine is away.
func TestOperationThatWaitsForAnotherAppIsCancelled(t *testing.T) {
	t.Parallel()
	for action, steps := range waitingSteps {
		for name, isAway := range map[string]bool{"now": false, "while its machine is away": true} {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
				var started appOperation
				if action == "create" || action == "change" {
					started = w.beginsWithPort(action, freePort(t))
				} else {
					w.machine().passesChecksOfOthers(w.db.ID)
					started = w.begins(action, "healthy")
					w.admin.waitForStep(started.ID, "waiting")
				}
				if isAway {
					kill(w.agent.cmd)
					<-w.agent.exited
					w.admin.waitForMachine("web", false)
				}

				if r := w.admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
					t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
				}
				if isAway {
					w.machine().startAgent("agent")
				}
				o := w.ends(started.ID)
				if o.Result != "cancelled" {
					t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
				}
				if want := steps[:slices.Index(steps, "waiting")+1]; !slices.Equal(o.steps(), want) {
					t.Errorf("the operation began the steps %v, want %v", o.steps(), want)
				}
				w.checkUntouched(action)
				if volumes := w.admin.volumes(); len(volumes) != 0 {
					t.Errorf("the server has the volumes %+v, want none", volumes)
				}
				if kept := w.machine().keptVolumes(); len(kept) != 0 {
					t.Errorf("the machine has the volumes %q, want none", kept)
				}
				w.machine().checksAppsWith("true")
				if len(started.Ports) > 0 {
					w.admin.checkFree(started.Ports)
				}
				if o := w.ends(w.begins(action, "healthy").ID); o.Result != "succeeded" {
					t.Errorf("the next operation has %s (%s), want succeeded", o.Result, o.Reason)
				}
			})
		}
	}
}

func TestAppIsNotCreatedIfTheCreationOfItsDependencyIsCancelled(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(`case "$5" in *slow*) while :; do sleep 0.02; done ;; esac`)
	db := readJSON[appOperation](admin, "app", "create", "blog/db", "--image", "slow", "--no-wait")
	admin.waitForStep(db.ID, "downloading")
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "db", "--no-wait")
	admin.waitForStep(started.ID, "waiting")

	if r := admin.cancel(db.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.waitForResult(started.ID, "failed")
	if reason, want := admin.operation(started.ID).Reason, "it depends on blog/db, which was not created"; reason != want {
		t.Errorf("the reason is %q, want %q", reason, want)
	}
	checkNothingWasCreated(t, admin, web)
}
