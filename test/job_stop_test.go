package test

import (
	"strings"
	"testing"
)

// startsJobWith starts an operation that runs the job blog/migrate, and returns it once
// the job runs, with how many containers the job had before.
func (c *computer) startsJobWith(web *computer, action string) (started appOperation, before int) {
	c.t.Helper()
	if action != "create" {
		before = web.containersOf(c.createdApp("blog/migrate", "--job").ID)
	}
	web.holdsJobs()
	started = readJSON[appOperation](c, append([]string{"app", action, "blog/migrate", "--no-wait"}, jobActions[action]...)...)
	c.waitForStep(started.ID, "running")
	return started, before
}

func TestRunningJobIsStopped(t *testing.T) {
	t.Parallel()
	const reason = "someone stopped it before it ended"
	for action, want := range map[string]struct {
		result, reason string
		revision       int
	}{
		"create": {"failed", reason, 1},
		"run":    {"cancelled", "", 1},
		"change": {"failed", reason, 2},
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			started, before := admin.startsJobWith(web, action)
			operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
			start := len(admin.auditLog())

			r := operator.change("stop", "blog/migrate")
			if r.exitCode != 0 {
				t.Errorf("app stop exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Stopped the job blog/migrate on web. The operation " + started.ID + ", which ran it, has the result " + want.result + "\n"; r.stdout != want {
				t.Errorf("app stop printed %q, want %q", r.stdout, want)
			}
			o := admin.operation(started.ID)
			if o.Result != want.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, want.result)
			}
			if o.Reason != want.reason {
				t.Errorf("the reason is %q, want %q", o.Reason, want.reason)
			}
			job := admin.jobNow()
			if job.State != "failed" {
				t.Errorf("the job is %s, want failed", job.State)
			}
			if job.LastRun == nil {
				t.Fatal("the job has no last run")
			}
			if job.LastRun.Operation != started.ID {
				t.Errorf("the last run of the job is of the operation %q, want %q", job.LastRun.Operation, started.ID)
			}
			if job.LastRun.Result != want.result {
				t.Errorf("the last run of the job has %s, want %s", job.LastRun.Result, want.result)
			}
			if job.Revision.Number != want.revision {
				t.Errorf("the job has the revision %d, want %d", job.Revision.Number, want.revision)
			}
			if state := web.systemd().appState(appPrefix + job.ID).Active; state != "inactive" {
				t.Errorf("the service of the job is %s, want inactive", state)
			}
			if got := web.containersOf(job.ID) - before; got != 1 {
				t.Errorf("the operation started %d containers, want 1", got)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "operator", Action: "stop-app", Target: "blog/migrate", Operation: started.ID, Result: "accepted"},
				{User: "admin", AccessTokenName: "first", Action: action + "-app", Target: "blog/migrate", Operation: started.ID, Result: want.result},
			})
		})
	}
}

func TestOperationThatOnlyRunsAJobIsCancelledAtAnyTime(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	started, _ := admin.startsJobWith(web, "run")
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)

	r := operator.cancel(started.ID)
	if r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Cancelled the operation " + started.ID + ", and the job blog/migrate was stopped before it ended\n"; r.stdout != want {
		t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
	}
	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if state := admin.jobNow().State; state != "failed" {
		t.Errorf("the job is %s, want failed", state)
	}
}

func TestOperationThatGivesAJobSomethingIsNotCancelledWhileTheJobRuns(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			started, _ := admin.startsJobWith(web, action)
			r := admin.cancel(started.ID, "--json")
			if r.exitCode != exitConflict {
				t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitConflict)
			}
			checkFailureSays(t, r, "too-late-to-cancel", "it began to run the job. To stop only the job: nori app stop blog/migrate")
			web.endsJob(started.AppID, 0)
			if o := admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
		})
	}
}

func TestStoppingAJobNeedsOperate(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	started, _ := admin.startsJobWith(web, "run")
	reader := signedInWith(t, admin.createProjectToken("reader", "read", "blog"), s)
	for name, r := range map[string]result{"app stop": reader.change("stop", "blog/migrate"), "operation cancel": reader.cancel(started.ID)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if r.exitCode != exitDenied {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
			}
		})
	}
	o := admin.operation(started.ID)
	if o.Result != "running" {
		t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if o.CancelRequested {
		t.Error("the operation says that someone cancelled it")
	}
}

func TestJobThatDoesNotRunHasNothingToStop(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	r := admin.change("stop", "blog/migrate")
	if r.exitCode != 0 {
		t.Errorf("app stop exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "The job blog/migrate does not run, so nothing changed\n"; r.stdout != want {
		t.Errorf("app stop printed %q, want %q", r.stdout, want)
	}
	now := admin.jobNow()
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
	if *now.LastRun != *job.LastRun {
		t.Errorf("the job has the last run %+v, want %+v", *now.LastRun, *job.LastRun)
	}
}

// Until its container starts, only the operation has something to stop.
func TestJobThatDoesNotRunYetIsStoppedWithItsOperation(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.holdsDownloads()
	started := admin.startsJob()
	admin.waitForStep(started.ID, "downloading")
	checkFailureSays(t, admin.change("stop", "blog/migrate", "--json"), "operation-running", started.ID)
	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	checkNothingWasCreated(t, admin, web)
}

func TestStoppedJobStaysStoppedIfItsAgentIsKilled(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]string{"create": "failed", "run": "cancelled", "change": "failed"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			started, before := i.admin.startsJobWith(i.web, action)
			release := i.web.makesSystemd("stops-held")
			stopping := readJSON[appOperation](i.admin, "app", "stop", "blog/migrate", "--no-wait")
			if stopping.ID != started.ID {
				t.Errorf("app stop answered with the operation %s, want %s", stopping.ID, started.ID)
			}
			waitUntil(t, "systemd is asked to stop the job", func() bool { return i.web.systemd().makesWait("stops-held") })

			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.losesApp(started.AppID)
			i.web.startAgent("agent")
			o := i.admin.ended(started.ID)
			if o.Result != want {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, want)
			}
			if want := "interrupted"; strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it not to say %q", o.Reason, want)
			}
			if got := i.web.containersOf(started.AppID) - before; got != 1 {
				t.Errorf("the operation started %d containers, want 1", got)
			}
		})
	}
}

func TestAppDoesNotStartAfterAJobThatSomeoneStopped(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.startsJobWith(web, "run")
	waiting := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "migrate=ended-well", "--no-wait")
	admin.waitForStep(waiting.ID, "waiting")
	admin.changed("stop", "blog/migrate")
	o := admin.ended(waiting.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "it depends on blog/migrate, which did not end well"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
}

func TestStoppingAJobNeedsItsMachine(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	started, _ := i.admin.startsJobWith(i.web, "run")
	i.agent.stop()
	i.admin.waitForMachine("web", false)
	checkFailureSays(t, i.admin.change("stop", "blog/migrate", "--json"), "machine-offline", "nothing changed")

	// Whoever cancels the operation does not need the machine now.
	r := i.admin.cancel(started.ID, "--json")
	if r.exitCode != exitNotKnown {
		t.Errorf("operation cancel exited with %d, want %d: %s", r.exitCode, exitNotKnown, r.stderr)
	}
	i.web.startAgent("agent")
	if o := i.admin.ended(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
}

// Without a time of its own, systemd ends any container that takes 90 seconds to stop.
func TestJobHasTheTimeToStopThatItAsksFor(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job", "--stop-timeout", "2m")
	for _, want := range []string{"StopTimeout=120", "TimeoutStopSec=180"} {
		if unit := web.unitOfApp(job.ID); !strings.Contains(unit, "\n"+want+"\n") {
			t.Errorf("the unit of the job does not have %s:\n%s", want, unit)
		}
	}
}

// replacesSecretOfRunningJob gives the secret blog/PASSWORD another value while the job
// blog/migrate runs, which has an ID. The job receives it the next time that it runs.
func (i *interruption) replacesSecretOfRunningJob(jobID string) {
	i.t.Helper()
	release := i.web.holdsJobs()
	running := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
	i.admin.waitForStep(running.ID, "running")
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		i.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.endsJob(jobID, 0)
	i.admin.ended(running.ID)
	release()
}

// The agent is killed after it gave the job its unit for this run, and before the job
// starts. Whoever cancelled the run since expects that it never happens.
func TestRunThatIsCancelledBeforeItsJobStartsNeverRuns(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"as it is": false, "with the new value of a secret": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			job := i.admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
			if replaced {
				i.replacesSecretOfRunningJob(job.ID)
			}
			before, containers := i.admin.jobNow().LastRun, i.web.containersOf(job.ID)
			release := i.web.makesSystemd("reloads-held")
			started := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
			waitUntil(t, "systemd is asked to read the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
			kill(i.agent.cmd)
			<-i.agent.exited
			i.admin.waitForMachine("web", false)
			if r := i.admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
				t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}

			release()
			i.web.startAgent("agent")
			if o := i.admin.ended(started.ID); o.Result != "cancelled" {
				t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
			}
			if got := i.web.containersOf(job.ID) - containers; got != 0 {
				t.Errorf("the job ran %d times after someone cancelled that, want none", got)
			}
			now := i.admin.jobNow()
			if now.State != "finished" {
				t.Errorf("the job is %s, want finished", now.State)
			}
			if *now.LastRun != *before {
				t.Errorf("the job has the last run %+v, want still %+v", *now.LastRun, *before)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the job has the drift %+v, want none", now.Drift)
			}
			i.admin.changed("run", "blog/migrate")
		})
	}
}
