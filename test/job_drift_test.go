package test

import (
	"slices"
	"testing"
)

// checkNoDrift fails the test if the job blog/migrate has drift.
func checkNoDrift(t *testing.T, admin *computer, when string) {
	t.Helper()
	if drift := admin.jobNow().Drift; len(drift) != 0 {
		t.Errorf("%s, the job has the drift %+v, want none", when, drift)
	}
}

// Each time that a job runs, the mark of its log in the unit is another one.
func TestJobThatNobodyChangedHasNoDrift(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job", "--variable", "TO=1")
	checkNoDrift(t, admin, "after its creation")
	for _, change := range [][]string{
		{"run"}, {"stop"}, {"change", "--variable", "TO=2"}, {"run"}, {"change", "--variable", "TO=3", "--run"}, {"go-back", "1"}, {"apply"}, {"run"},
	} {
		admin.changed(change[0], "blog/migrate", change[1:]...)
		checkNoDrift(t, admin, "after app "+change[0])
	}

	web.failsToRunApps()
	if r := admin.change("run", "blog/migrate"); r.exitCode != exitNotDone {
		t.Fatalf("app run exited with %d, want %d", r.exitCode, exitNotDone)
	}
	checkNoDrift(t, admin, "after it failed")
	web.runsAppsAgain()

	web.holdsJobs()
	running := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(running.ID, "running")
	checkNoDrift(t, admin, "while it runs")
	admin.changed("stop", "blog/migrate")
	checkNoDrift(t, admin, "after someone stopped it")
	if got := web.containersOf(job.ID); got != 7 {
		t.Errorf("the job had %d containers, want 7: one for each time that someone asked", got)
	}
}

func TestDriftOfAJobIsBesideHowItEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens     func(web *computer, id string)
		kind, state string
	}{
		"when its unit was changed":        {func(web *computer, id string) { web.editsUnit(id, "Restart=no", "Restart=always") }, "unit-changed", "finished"},
		"when its unit was deleted":        {(*computer).deletesUnit, "unit-missing", "finished"},
		"when systemd ran it":              {func(web *computer, id string) { web.asksSystemd("start", id) }, "started", "finished"},
		"while it runs because of systemd": {func(web *computer, id string) { web.holdsJobs(); web.asksSystemd("start", id) }, "started", "running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			job := admin.createdApp("blog/migrate", "--job")
			test.happens(web, job.ID)
			now := admin.jobNow()
			if got := kindsOf(now.Drift); !slices.Equal(got, []string{test.kind}) || now.State != test.state {
				t.Errorf("the job is %s with the drift %v, want %s with %s", now.State, got, test.state, test.kind)
			}

			containers := web.containersOf(job.ID)
			for _, change := range [][]string{
				{"run"}, {"stop"}, {"change", "--variable", "A=1"}, {"change", "--variable", "A=1", "--run"}, {"change", "--run"}, {"update-image"},
			} {
				r := admin.change(change[0], "blog/migrate", append(change[1:], "--json")...)
				checkFailureSays(t, r, "drift", "nori app apply blog/migrate")
			}
			if got := web.containersOf(job.ID); got != containers {
				t.Errorf("Nori ran a job with drift %d times, want none", got-containers)
			}

			r := admin.change("apply", "blog/migrate")
			if want := "Applied again what Nori recorded of the job blog/migrate on web. It did not run because of that\n"; r.exitCode != 0 || r.stdout != want {
				t.Errorf("app apply exited with %d and printed %q, want 0 and %q", r.exitCode, r.stdout, want)
			}
			if now := admin.jobNow(); len(now.Drift) != 0 || now.State != "finished" || *now.LastRun != *job.LastRun {
				t.Errorf("after it was applied again, the job is %s with the drift %+v and the last run %+v, want finished as before, without drift", now.State, now.Drift, now.LastRun)
			}
			if got := web.containersOf(job.ID); got != containers {
				t.Errorf("applying the job again ran it %d times, want none", got-containers)
			}
			release := web.holdsJobs() // which one of the cases does too
			release()
			admin.changed("run", "blog/migrate")
			if got := web.containersOf(job.ID); got != containers+1 {
				t.Errorf("app run then ran the job %d times, want 1", got-containers)
			}
		})
	}
}
