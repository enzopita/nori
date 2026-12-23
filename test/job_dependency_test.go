package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// needsJob is the app blog/web, which waits until the job blog/migrate ended well.
type needsJob struct {
	*interruption
	job, web   app
	containers int // that the app had until now
	unit       string
}

// startsNeedingJob creates the job, which ends well, and then blog/web unless the action
// creates it. Each job that starts later runs until the test ends it.
func startsNeedingJob(t *testing.T, action string) *needsJob {
	t.Helper()
	n := &needsJob{interruption: startsInterruption(t)}
	n.job = n.admin.createdApp("blog/migrate", "--job")
	if action != "create" {
		n.web = n.admin.createdApp("blog/web", "--depends-on", "migrate=ended-well")
		if action == "start" {
			n.admin.changed("stop", "blog/web")
		}
		n.containers, n.unit = n.machine().containersOf(n.web.ID), n.machine().unitOfApp(n.web.ID)
	}
	n.machine().holdsJobs()
	return n
}

func (n *needsJob) machine() *computer { return n.interruption.web }

// runsJob starts the job, and returns the operation once it runs.
func (n *needsJob) runsJob() appOperation {
	n.t.Helper()
	started := readJSON[appOperation](n.admin, "app", "run", "blog/migrate", "--no-wait")
	n.admin.waitForStep(started.ID, "running")
	return started
}

// ranJob runs the job until it ends with an exit code.
func (n *needsJob) ranJob(exitCode int) {
	n.t.Helper()
	started := n.runsJob()
	n.machine().endsJob(n.job.ID, exitCode)
	n.admin.ended(started.ID)
}

// begins starts an action on blog/web.
func (n *needsJob) begins(action string) appOperation {
	n.t.Helper()
	args := append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)
	if action == "create" {
		args = append(args, "--image", "nginx:1.29", "--depends-on", "migrate=ended-well")
	}
	return readJSON[appOperation](n.admin, args...)
}

// checkUntouched fails the test if the app is not as it was before an action.
func (n *needsJob) checkUntouched(action string) {
	n.t.Helper()
	if action == "create" {
		if apps := n.admin.apps(); len(apps) != 1 {
			n.t.Errorf("there are %d apps, want only the job", len(apps))
		}
		return
	}
	if got := n.machine().containersOf(n.web.ID); got != n.containers {
		n.t.Errorf("the app got %d containers more, want none", got-n.containers)
	}
	if got := n.machine().unitOfApp(n.web.ID); got != n.unit {
		n.t.Errorf("the unit is\n%s\nwant it as it was:\n%s", got, n.unit)
	}
}

func TestAppWaitsUntilAJobEndedWell(t *testing.T) {
	t.Parallel()
	for action, steps := range waitingSteps {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			n := startsNeedingJob(t, action)
			n.runsJob()
			started := n.begins(action)
			n.admin.waitForStep(started.ID, "waiting")
			if action != "create" && n.machine().containersOf(n.web.ID) != n.containers {
				t.Error("the app started before the job ended")
			}
			n.machine().endsJob(n.job.ID, 0)
			o := n.admin.ended(started.ID)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if !slices.Equal(o.steps(), steps) {
				t.Errorf("the steps are %q, want %q", o.steps(), steps)
			}
			if got := n.machine().containersOf(n.job.ID); got != 2 {
				t.Errorf("the job had %d containers, want 2, because the app never runs it", got)
			}
		})
	}
}

func TestAppStaysAsItWasIfAJobDoesNotEndWell(t *testing.T) {
	t.Parallel()
	for action := range waitingSteps {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			n := startsNeedingJob(t, action)
			n.runsJob()
			started := n.begins(action)
			n.admin.waitForStep(started.ID, "waiting")
			n.machine().endsJob(n.job.ID, 3)

			o := n.admin.ended(started.ID)
			const want = "it depends on blog/migrate, which did not end well the last time that it ran, and nothing runs it again by itself. To run it: nori app run blog/migrate"
			if o.Result != "failed" {
				t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
			}
			if o.Reason != want {
				t.Errorf("the reason is %q, want %q", o.Reason, want)
			}
			n.checkUntouched(action)
		})
	}
}

// Which revision the job had does not matter.
func TestOnlyTheLastTimeThatAJobRanCounts(t *testing.T) {
	t.Parallel()
	n := startsNeedingJob(t, "restart")
	n.ranJob(3)
	if o := n.admin.ended(n.begins("restart").ID); o.Result != "failed" {
		t.Errorf("after the job failed, the operation has %s, want failed", o.Result)
	}
	n.checkUntouched("restart")

	n.ranJob(0)
	n.admin.changed("change", "blog/migrate", "--variable", "TO=2")
	if o := n.admin.ended(n.begins("restart").ID); o.Result != "succeeded" {
		t.Errorf("after the job ended well and was changed without running, the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

// The server knows how the job ended when it accepts the operation of the app. What the
// job does after that counts too.
func TestJobThatRunsWhileAnAppDownloadsCounts(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before, meanwhile int // exit codes of the job
		result            string
	}{
		"and ends well": {3, 0, "succeeded"},
		"and fails":     {0, 3, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := startsNeedingJob(t, "change")
			n.ranJob(test.before)
			release := n.machine().holdsDownloads()
			started := n.begins("change")
			n.admin.waitForStep(started.ID, "downloading")
			n.ranJob(test.meanwhile)
			release()
			if o := n.admin.ended(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
		})
	}
}

// The machine forgets old operations, and the server does not.
func TestJobThatRanLongAgoCounts(t *testing.T) {
	t.Parallel()
	n := startsNeedingJob(t, "restart")
	forgotten := filepath.Join(filepath.Dir(n.machine().agentFile()), "operations", n.job.LastRun.Operation)
	if _, err := os.Stat(forgotten); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(forgotten); err != nil {
		t.Fatal(err)
	}
	if o := n.admin.ended(n.begins("restart").ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestAppWaitsForAJobForAsLongAsItTakes(t *testing.T) {
	t.Parallel()
	n := startsNeedingJob(t, "restart")
	n.runsJob()
	started := n.begins("restart")
	n.admin.waitForStep(started.ID, "waiting")
	outlastsReadyLimit(t)
	if o := n.admin.operation(started.ID); o.Result != "running" {
		t.Errorf("after the time that any other app has, the operation has %s (%s), want running", o.Result, o.Reason)
	}
	n.machine().endsJob(n.job.ID, 0)
	if o := n.admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestSystemdNeverStartsAJobForAnApp(t *testing.T) {
	t.Parallel()
	n := startsNeedingJob(t, "restart")
	if strings.Contains(n.unit, n.job.ID) {
		t.Errorf("the unit of the app is\n%s\nwant it without the job", n.unit)
	}
	n.admin.changed("restart", "blog/web")
	if got := n.machine().containersOf(n.job.ID); got != 1 {
		t.Errorf("after a restart of the app that needs it, the job had %d containers, want 1", got)
	}
}

func TestJobWaitsForTheAppsThatItNeeds(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	db := admin.createdApp("blog/db", "--health-cmd", "ready")
	job := admin.createdApp("blog/migrate", "--job", "--depends-on", "db=healthy")

	web.passesChecksOfOthers(db.ID)
	started := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	if got := web.containersOf(job.ID); got != 1 {
		t.Errorf("the job had %d containers before the app that it needs was healthy, want 1", got)
	}
	web.checksAppsWith("true")
	o := admin.ended(started.ID)
	if o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if want := []string{"waiting", "starting", "running"}; !slices.Equal(o.steps(), want) {
		t.Errorf("the steps are %q, want %q", o.steps(), want)
	}
}

func TestWhatAnAppWaitsForDependsOnWhetherTheOtherIsAJob(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createdApp("blog/migrate", "--job")
	admin.createdApp("blog/db", "--health-cmd", "ready")
	for needs, says := range map[string]string{ //nolint:paralleltest // the cases share a server
		"migrate":         "the app is a job, so another one can only wait until it ended well: --depends-on migrate=ended-well",
		"migrate=healthy": "the app is a job, so another one can only wait until it ended well: --depends-on migrate=ended-well",
		"db=ended-well":   "the app is not a job, so it never ends well. Wait until it started or is healthy",
	} {
		t.Run(needs, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--depends-on", needs, "--json")
			checkFailureSays(t, r, "invalid-request", says+" (body.document.dependencies[0].until)")
		})
	}
}
