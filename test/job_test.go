package test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// startsJob starts the operation that creates the job blog/migrate, and does not wait for
// it.
func (c *computer) startsJob() appOperation {
	c.t.Helper()
	return readJSON[appOperation](c, "app", "create", "blog/migrate", "--image", "nginx:1.29", "--job", "--no-wait")
}

// jobNow returns the job blog/migrate as it is now.
func (c *computer) jobNow() app {
	c.t.Helper()
	return readJSON[app](c, "app", "show", "blog/migrate")
}

// ended waits until an operation ends, and returns it.
func (c *computer) ended(id string) appOperation {
	c.t.Helper()
	// One that is stuck, also while a change goes back, ends only once its time is over.
	waitAtMost(c.t, 2*stuckLimit+patience, "the operation ends", func() bool { return c.operation(id).EndedAt != "" })
	return c.operation(id)
}

// checkFailureSays fails the test if a command was not refused with a code, and with a text
// that says something.
func checkFailureSays(t *testing.T, r result, code, says string) {
	t.Helper()
	refused := parseFailure(t, r.stderr)
	if refused.Code != code {
		t.Errorf("the code is %q, want %q", refused.Code, code)
	}
	if !strings.Contains(refused.Error, says) {
		t.Errorf("printed %q, want it to say %q", refused.Error, says)
	}
}

func TestJobRunsOnceAndSaysHowItEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		exitCode              int
		result, reason, state string
	}{
		"well":          {0, "succeeded", "", "finished"},
		"with an error": {3, "failed", "it ended with the exit code 3", "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.holdsJobs()
			started := admin.startsJob()
			admin.waitForStep(started.ID, "running")
			if state := admin.jobNow().State; state != "running" {
				t.Errorf("while it runs, the job is %s, want running", state)
			}

			web.endsJob(started.AppID, test.exitCode)
			o := admin.ended(started.ID)
			if o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
			}
			if want := []string{"downloading", "starting", "running"}; !slices.Equal(o.steps(), want) {
				t.Errorf("the operation had the steps %v, want %v", o.steps(), want)
			}
			job := admin.jobNow()
			if job.State != test.state {
				t.Errorf("the job is %s, want %s", job.State, test.state)
			}
			if job.Revision == nil {
				t.Fatal("there is no revision")
			}
			if !job.Revision.Tried {
				t.Error("nobody tried the revision")
			}
			if job.Revision.Ready != (test.exitCode == 0) {
				t.Errorf("that the revision is ready is %t, want %t", job.Revision.Ready, test.exitCode == 0)
			}
			if got := web.containersOf(job.ID); got != 1 {
				t.Errorf("the job had %d containers, want 1", got)
			}
			if web.startsWithMachine(job.ID) {
				t.Error("the job starts with the machine")
			}
		})
	}
}

// systemd can say that a job ended well which did not.
func TestJobDoesNotEndWellOnlyBecauseSystemdSaysSo(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ends   func(web *computer, id string)
		reason string
	}{
		"when it ended with an error": {func(web *computer, id string) { web.endsJob(id, 3) }, "it ended with the exit code 3"},
		"when its container is gone":  {(*computer).endsJobWithoutContainer, "something removed its container"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.holdsJobs()
			web.endsJobsUnseen()
			started := admin.startsJob()
			admin.waitForStep(started.ID, "running")
			waiting := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "migrate=ended-well", "--no-wait")
			admin.waitForStep(waiting.ID, "waiting")

			test.ends(web, started.AppID)
			o := admin.ended(started.ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
			}
			if !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
			}
			if state := admin.jobNow().State; state != "failed" {
				t.Errorf("the job is %s, want failed", state)
			}
			if o := admin.ended(waiting.ID); o.Result == "succeeded" {
				t.Error("the app that needs the job started")
			}
		})
	}
}

func TestCreatingAJobSaysHowItEnded(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)

	r := admin.createApp("blog/migrate", "--image", "nginx:1.29", "--job")
	if r.exitCode != 0 {
		t.Errorf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the job blog/migrate on web, and it ended well\n"; r.stdout != want {
		t.Errorf("app create printed %q, want %q", r.stdout, want)
	}
	if want := "Downloading nginx:1.29 on web\nStarting the container\nWaiting until the job ends\n"; r.stderr != want {
		t.Errorf("app create showed the progress %q, want %q", r.stderr, want)
	}
	if text, want := admin.nori("", "app", "show", "blog/migrate").stdout, "State:    finished\n"; !strings.Contains(text, want) {
		t.Errorf("app show printed %q, want it to say %q", text, want)
	}

	web.failsToRunApps()
	r = admin.createApp("blog/import", "--image", "nginx:1.29", "--job")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d for a job that failed, want %d", r.exitCode, exitNotDone)
	}
	if want := "the job blog/import was created, but it did not end well, and nothing runs it again by itself: it ended with the exit code 3."; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
}

func TestWhetherAnAppIsAJobCannotChange(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	job, web := admin.createdApp("blog/migrate", "--job"), admin.createdApp("blog/web")
	tool := newTool(t, s)
	for name, response := range map[string]*http.Response{ //nolint:paralleltest // the cases share a server
		"a job":              tool.replace(job, `{"image":"nginx:1.30"}`),
		"an app that is not": tool.replace(web, `{"image":"nginx:1.30","job":true}`),
	} {
		t.Run(name, func(t *testing.T) {
			refused := parseFailure(t, readAll(t, response))
			if refused.Code != "invalid-request" {
				t.Errorf("the code is %q, want invalid-request", refused.Code)
			}
			if got, want := locationsOf(refused), []string{"body.document.job"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
		})
	}
	now := admin.jobNow()
	if *now.Revision != *job.Revision {
		t.Errorf("the job has the revision %+v, want %+v", *now.Revision, *job.Revision)
	}
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
}

func TestJobRefusesWhatOnlyAnAppThatGoesOnCanHave(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for option, args := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"health_check":       {"--health-cmd", "ready"},
		"ready_timeout":      {"--ready-timeout", "1m"},
		"stay_after_failure": {"--stay-after-failure"},
	} {
		t.Run(option, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.createApp(append([]string{"blog/migrate", "--image", "nginx:1.29", "--job", "--json"}, args...)...)
			refused := parseFailure(t, r.stderr)
			if refused.Code != "invalid-request" {
				t.Errorf("the code is %q, want invalid-request", refused.Code)
			}
			if got, want := locationsOf(refused), []string{"body.document." + option}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
		})
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestJobRunsAgainOnlyWhenSomeoneAsks(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	start := len(admin.auditLog())
	operator := signedInWith(t, admin.createProjectToken("client", "operate", "blog"), s)

	r := operator.change("run", "blog/migrate")
	if r.exitCode != 0 {
		t.Errorf("app run exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Ran the job blog/migrate on web, and it ended well\n"; r.stdout != want {
		t.Errorf("app run printed %q, want %q", r.stdout, want)
	}
	if want := "Starting the container\nWaiting until the job ends\n"; r.stderr != want {
		t.Errorf("app run showed the progress %q, want %q", r.stderr, want)
	}
	ran := admin.auditLog()[start+1:] // after the one of the access token
	client := entry{User: "admin", AccessTokenName: "client", Action: "run-app", Target: "blog/migrate", Operation: ran[0].Operation}
	accepted, succeeded := client, client
	accepted.Result, succeeded.Result = "accepted", "succeeded"
	checkEntries(t, ran, []entry{accepted, succeeded})
	if got := web.containersOf(job.ID); got != 2 {
		t.Errorf("the job had %d containers, want 2", got)
	}
	now := admin.jobNow()
	if *now.Revision != *job.Revision {
		t.Errorf("the job has the revision %+v, want %+v", *now.Revision, *job.Revision)
	}
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
}

func TestRunningAJobNeedsOperate(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	reader := signedInWith(t, admin.createProjectToken("client", "read", "blog"), s)

	checkFailureSays(t, reader.change("run", "blog/migrate", "--json"), "permission-denied", "operate")
	if got := web.containersOf(job.ID); got != 1 {
		t.Errorf("the job had %d containers, want only the one of its creation", got)
	}
}

func TestActionOfAnotherKindOfAppIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job, goesOn := admin.createdApp("blog/migrate", "--job"), admin.createdApp("blog/web")
	for _, test := range []struct{ action, name, code, says string }{
		{"start", "blog/migrate", "app-is-job", "nori app run"},
		{"restart", "blog/migrate", "app-is-job", "nori app run"},
		{"run", "blog/web", "app-is-not-job", "nori app start"},
	} {
		t.Run(test.action+" "+test.name, func(t *testing.T) {
			admin := admin.in(t)
			checkFailureSays(t, admin.change(test.action, test.name, "--json"), test.code, test.says)
		})
	}
	for _, id := range []string{job.ID, goesOn.ID} { //nolint:paralleltest // the cases above share a server
		if got := web.containersOf(id); got != 1 {
			t.Errorf("the app %s had %d containers, want only the one of its creation", id, got)
		}
	}
}

func TestChangeOfAJobRunsItOnlyIfAsked(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")

	r := admin.change("change", "blog/migrate", "--variable", "TO=2")
	if r.exitCode != 0 {
		t.Errorf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Changed the job blog/migrate on web to the revision 2. It did not run with it. To run it: nori app run blog/migrate\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}
	now := admin.jobNow()
	if now.Revision.Number != 2 {
		t.Errorf("the job has the revision %d, want 2", now.Revision.Number)
	}
	if now.Revision.Tried {
		t.Error("someone tried the revision of the job")
	}
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
	if got := web.containersOf(job.ID); got != 1 {
		t.Errorf("after a change, the job had %d containers, want only the one of its creation", got)
	}

	r = admin.change("change", "blog/migrate", "--variable", "TO=3", "--run")
	if r.exitCode != 0 {
		t.Errorf("app change --run exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Changed the job blog/migrate on web to the revision 3, and it ended well\n"; r.stdout != want {
		t.Errorf("app change --run printed %q, want %q", r.stdout, want)
	}
	shown := admin.jobNow()
	if shown.Revision.Number != 3 {
		t.Errorf("the job has the revision %d, want 3", shown.Revision.Number)
	}
	if !shown.Revision.Ready {
		t.Error("the revision of the job is not ready")
	}
	if shown.State != "finished" {
		t.Errorf("the job is %s, want finished", shown.State)
	}
	if got := web.containersOf(job.ID); got != 2 {
		t.Errorf("after a change that runs it, the job had %d containers, want 2", got)
	}
	checkUnitHas(t, web.unitOfApp(job.ID), `Environment="TO=3"`)
}

func TestSameDocumentRunsAJobOnlyIfAsked(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job", "--variable", "TO=1")
	admin.changed("change", "blog/migrate", "--variable", "TO=1")
	if got := web.containersOf(job.ID); got != 1 {
		t.Errorf("after the same document again, the job had %d containers, want 1", got)
	}
	admin.changed("change", "blog/migrate", "--variable", "TO=1", "--run")
	if got := web.containersOf(job.ID); got != 2 {
		t.Errorf("after the same document with --run, the job had %d containers, want 2", got)
	}
	if now := admin.jobNow(); *now.Revision != *job.Revision {
		t.Errorf("the job has the revision %+v, want still %+v", now.Revision, job.Revision)
	}
}

func TestOnlyAJobRunsWithAChange(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	refused := parseFailure(t, admin.change("change", "blog/web", "--variable", "A=1", "--run", "--json").stderr)
	if refused.Code != "invalid-request" {
		t.Errorf("the code is %q, want invalid-request", refused.Code)
	}
	if want := []string{"body.run"}; !slices.Equal(locationsOf(refused), want) {
		t.Errorf("the code is %q, want %q", locationsOf(refused), want)
	}
	if now := admin.appNow(); now.Revision.Number != 1 {
		t.Errorf("the app has the revision %d, want still 1", now.Revision.Number)
	}
}

func TestFailedJobIsNeitherRepeatedNorUndone(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	web.failsToRunApps()

	r := admin.change("change", "blog/migrate", "--variable", "TO=2", "--run")
	if r.exitCode != exitNotDone {
		t.Errorf("app change --run exited with %d, want %d", r.exitCode, exitNotDone)
	}
	const want = "the job blog/migrate was changed to the revision 2, but it did not end well with it, and nothing runs it again or undoes it by itself: it ended with the exit code 3."
	if !strings.Contains(r.stderr, want) {
		t.Errorf("app change --run printed %q, want it to say %q", r.stderr, want)
	}
	now := admin.jobNow()
	if now.Revision.Number != 2 {
		t.Errorf("the job has the revision %d, want 2", now.Revision.Number)
	}
	if !now.Revision.Tried {
		t.Error("nobody tried the revision of the job")
	}
	if now.Revision.Ready {
		t.Error("the revision of the job is ready")
	}
	if now.State != "failed" {
		t.Errorf("the job is %s, want failed", now.State)
	}
	checkUnitHas(t, web.unitOfApp(job.ID), `Environment="TO=2"`)

	r = admin.change("run", "blog/migrate")
	if r.exitCode != exitNotDone {
		t.Errorf("app run exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := "the job blog/migrate did not end well, and nothing runs it again by itself: it ended with the exit code 3."; !strings.Contains(r.stderr, want) {
		t.Errorf("app run printed %q, want it to say %q", r.stderr, want)
	}
	if got := web.containersOf(job.ID); got != 3 {
		t.Errorf("the job had %d containers, want 3: one for each time that someone asked", got)
	}
	web.runsAppsAgain()
	admin.changed("run", "blog/migrate")
	shown := admin.jobNow()
	if !shown.Revision.Ready {
		t.Error("the revision of the job is not ready")
	}
	if shown.State != "finished" {
		t.Errorf("the job is %s, want finished", shown.State)
	}
}

// outlastsReadyLimit waits for longer than an app has to become ready, so that anything
// with that limit would have failed.
func outlastsReadyLimit(t *testing.T) {
	t.Helper()
	limit, err := time.ParseDuration(shortTimes["podman.readyLimit"])
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(limit + time.Second)
}

func TestJobHasNoTimeLimit(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.holdsJobs()
	started := admin.startsJob()
	admin.waitForStep(started.ID, "running")
	outlastsReadyLimit(t)
	if o := admin.operation(started.ID); o.Result != "running" {
		t.Errorf("after the time of an app that has to become ready, the operation has %s (%s), want running", o.Result, o.Reason)
	}
	web.endsJob(started.AppID, 0)
	if o := admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestLogsOfEachTimeThatAJobRanAreReadApart(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.holdsJobs()
	created := admin.startsJob()
	ran := map[string]string{}
	runs := func(o appOperation, text string) {
		admin.waitForStep(o.ID, "running")
		web.appWrites(created.AppID, written{text: text})
		web.endsJob(created.AppID, 0)
		admin.ended(o.ID)
		ran[o.ID] = text + "\n"
	}
	runs(created, "of the creation")
	runs(readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait"), "of the second time")
	runs(readJSON[appOperation](admin, "app", "change", "blog/migrate", "--variable", "TO=2", "--run", "--no-wait"), "of the change")
	runs(readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait"), "after the change")

	for operation, want := range ran {
		if got := admin.logsOf("blog/migrate", "--operation", operation).stdout; got != want {
			t.Errorf("app logs printed %q of one time, want %q", got, want)
		}
	}
	for revision, want := range map[string]string{"1": "of the creation\nof the second time\n", "2": "of the change\nafter the change\n"} { //nolint:paralleltest // the cases share a server
		t.Run("the revision "+revision, func(t *testing.T) {
			admin := admin.in(t)
			if got := admin.logsOf("blog/migrate", "--revision", revision).stdout; got != want {
				t.Errorf("app logs printed %q, want %q", got, want)
			}
		})
	}
}

func TestJobLeadsToTheLogOfTheLastTimeThatItRan(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/migrate", "--job")
	web.failsToRunApps()

	failed := admin.change("run", "blog/migrate")
	last := admin.jobNow().LastRun
	if last == nil {
		t.Fatal("there is no last run")
	}
	if last.Result != "failed" {
		t.Fatalf("the last run has %s, want failed", last.Result)
	}
	if last.EndedAt == "" {
		t.Fatal("the last run did not end")
	}
	logs := "nori app logs blog/migrate --operation " + last.Operation + "\n"
	if want := "To see what the app wrote: " + logs; !strings.HasSuffix(failed.stderr, want) {
		t.Errorf("app run printed %q, want %q at the end", failed.stderr, want)
	}
	if text, want := admin.nori("", "app", "show", "blog/migrate").stdout, "Last run: failed at "+last.EndedAt+"\nLog:      "+logs; !strings.Contains(text, want) {
		t.Errorf("app show printed %q, want it to say %q", text, want)
	}
	admin.changed("change", "blog/migrate", "--variable", "TO=2")
	now := admin.jobNow()
	if now.LastRun == nil {
		t.Fatal("after a change that did not run it, the job has no last run")
	}
	if *now.LastRun != *last {
		t.Errorf("after a change that did not run it, the job has the last run %+v, want %+v", *now.LastRun, *last)
	}
	if now.State != "failed" {
		t.Errorf("after a change that did not run it, the job is %s, want failed", now.State)
	}
}

func TestJobKeepsItsDataInVolumes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job", "--volume", "first:/first")
	for _, args := range [][]string{{"--volume", "second:/second", "--run"}, {"--volume", "third:/third"}} {
		admin.changed("change", "blog/migrate", args...)
	}
	var names []string
	for _, v := range admin.jobNow().Volumes {
		names = append(names, v.Name)
	}
	if want := []string{"first", "second", "third"}; !slices.Equal(names, want) {
		t.Errorf("the job has the volumes %v, want %v", names, want)
	}
	if kept := web.keptVolumes(); len(kept) != 3 {
		t.Errorf("the machine has the volumes %v, want 3", kept)
	}
	if got := strings.Count(web.unitOfApp(job.ID), "\nVolume="); got != 3 {
		t.Errorf("the unit has %d volumes, want 3:\n%s", got, web.unitOfApp(job.ID))
	}

	// A change that does not get as far as the job leaves no volume.
	web.pullsWith("exit 1")
	if r := admin.change("change", "blog/migrate", "--image", "nginx:1.30", "--volume", "fourth:/fourth", "--run"); r.exitCode != exitNotDone {
		t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if volumes := admin.volumes(); len(volumes) != 3 {
		t.Errorf("the server has the volumes %+v, want 3", volumes)
	}
}

func TestJobKeepsItsPorts(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	ports := admin.createdApp("blog/web", "--job", "--port", "80").Ports
	admin.checkPorts(web, ports, "the creation, although the job ended")

	added := openPort(freePort(t), 443)
	admin.changed("change", "blog/web", "--port", fmt.Sprintf("%d:443", added.Machine), "--run")
	admin.checkPorts(web, append(ports, added), "a change that ran the job")
	admin.changed("run", "blog/web")
	admin.checkPorts(web, append(ports, added), "another run")

	admin.changed("change", "blog/web", "--remove-port", "443")
	admin.checkPorts(web, ports, "a change that did not run the job")
	admin.checkFree([]appPort{added})
}
