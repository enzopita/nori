package test

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestJobThatDoesNotRunGetsTheNewValueForItsNextRun(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	job := admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a")
	before := web.containersOf(job.ID)

	r := admin.replaceSecret("PASSWORD", newSecretValue)
	if r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	want := "Replaced the secret PASSWORD of the project blog:\n" +
		"  migrate on web: prepared: it is a job, and gets the new value the next time that it runs\n"
	if r.stdout != want {
		t.Errorf("secret replace printed:\n%s\nwant:\n%s", r.stdout, want)
	}
	if got := web.containersOf(job.ID); got != before {
		t.Errorf("the job had %d containers, want still %d, because nothing runs it", got, before)
	}
	if got := web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue, newSecretValue}) {
		t.Errorf("Podman has the values %q, want only the new one", got)
	}
	now := readJSON[outdatedApp](admin, "app", "show", "blog/migrate")
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the job has the drift %+v, want none", now.Drift)
	}
	if len(now.Outdated) != 0 {
		t.Errorf("the job has the outdated secrets %q, want none", now.Outdated)
	}

	admin.changed("run", "blog/migrate")
	if got := web.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
		t.Errorf("the next run receives %q, want the new value", got)
	}
}

// startsJobWithSecret starts an operation that runs the job blog/migrate, which uses the
// secret PASSWORD, and returns it once the job runs.
func (c *computer) startsJobWithSecret(web *computer, action string) (started appOperation, job app) {
	c.t.Helper()
	uses := []string{"-e", "A=" + asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a"}
	args := map[string][]string{"create": append([]string{"--image", "nginx:1.29", "--job"}, uses...), "run": nil, "change": {"--run", "-e", "B=1"}}[action]
	if action != "create" {
		c.createdApp("blog/migrate", append([]string{"--job"}, uses...)...)
	}
	web.holdsJobs()
	started = readJSON[appOperation](c, append([]string{"app", action, "blog/migrate", "--no-wait"}, args...)...)
	c.waitForStep(started.ID, "running")
	return started, readJSON[app](c, "app", "show", "blog/migrate")
}

func TestJobThatRunsGoesOnWithTheValueThatItReceived(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "run", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			started, job := admin.startsJobWithSecret(web, action)
			unit, containers := web.unitOfApp(job.ID), web.containersOf(job.ID)

			r := admin.replaceSecret("PASSWORD", newSecretValue)
			if r.exitCode != 0 {
				t.Fatalf("while the job runs, secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
			want := "Replaced the secret PASSWORD of the project blog:\n" +
				"  migrate on web: prepared: it is a job that runs now with the value from before, and gets the new value the next time that it runs\n"
			if r.stdout != want {
				t.Errorf("secret replace printed:\n%s\nwant:\n%s", r.stdout, want)
			}
			o := admin.operation(admin.lastReplacement())
			if o.Result != "succeeded" {
				t.Errorf("the replacement has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if want := map[string]string{"migrate": "prepared"}; !maps.Equal(o.results(), want) {
				t.Errorf("the replacement has the results %v, want %v", o.results(), want)
			}
			if got := web.unitOfApp(job.ID); got != unit {
				t.Errorf("the replacement changed the unit of the job that runs to\n%s\nfrom\n%s", got, unit)
			}
			if got := web.variablesInSecrets(job.ID)["A"]; got != secretValue {
				t.Errorf("the job that runs has %q, want what it received", got)
			}
			now := readJSON[outdatedApp](admin, "app", "show", "blog/migrate")
			if now.State != "running" {
				t.Errorf("the job is %s, want running", now.State)
			}
			if len(now.Outdated) != 0 {
				t.Errorf("the job has the outdated secrets %q, want none", now.Outdated)
			}

			web.endsJob(job.ID, 0)
			waitUntil(t, "the job ends", func() bool { return admin.operation(started.ID).Result != "running" })
			if got := admin.operation(started.ID); got.Result != "succeeded" {
				t.Errorf("the job ended as %s (%s), want succeeded", got.Result, got.Reason)
			}
			if got := web.containersOf(job.ID); got != containers {
				t.Errorf("the job had %d containers, want still %d, because nothing ran it again", got, containers)
			}
			shown := readJSON[outdatedApp](admin, "app", "show", "blog/migrate")
			if shown.State != "finished" {
				t.Errorf("the job is %s, want finished", shown.State)
			}
			if len(shown.Drift) != 0 {
				t.Errorf("the job has the drift %+v, want none", shown.Drift)
			}
			if len(shown.Outdated) != 0 {
				t.Errorf("the job has the outdated secrets %q, want none", shown.Outdated)
			}

			next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
			admin.waitForStep(next.ID, "running")
			if got := web.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
				t.Errorf("the next run receives %q, want the new value", got)
			}
			if got := web.filesInSecrets(job.ID)["/run/a uid=0,gid=0,mode=0444"]; got != newSecretValue {
				t.Errorf("the next run receives the file %q, want the new value", got)
			}
			if !strings.Contains(web.unitOfApp(job.ID), next.ID) {
				t.Error("what the next run writes cannot be told apart, because the unit does not name its operation")
			}
			web.endsJob(job.ID, 0)
			waitUntil(t, "the job ends again", func() bool { return admin.operation(next.ID).Result == "succeeded" })
			if got := web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue, newSecretValue}) {
				t.Errorf("Podman has the values %q, want only the new one", got)
			}
			current := readJSON[outdatedApp](admin, "app", "show", "blog/migrate")
			if current.State != "finished" {
				t.Errorf("after the next run, the job is %s, want finished", current.State)
			}
			if len(current.Drift) != 0 {
				t.Errorf("after the next run, the job has the drift %+v, want none", current.Drift)
			}
			if len(current.Outdated) != 0 {
				t.Errorf("after the next run, the job has the outdated secrets %q, want none", current.Outdated)
			}
		})
	}
}

// Until a job runs, its machine can still need the value, and nobody would know which one it
// gets.
func TestJobIsNotRunWhileItsSecretIsReplaced(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	job := admin.createdApp("blog/migrate", "--machine", "web", "--job", "-e", "A="+asSecret("PASSWORD"))
	web.holdsJobs()
	running := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(running.ID, "running")
	release := db.holdsStarts()
	started := admin.startsReplacement()
	admin.waitForPartOf(started.ID, "api", "starting")
	if want := map[string]string{"api": "replacing", "migrate": "prepared"}; !maps.Equal(admin.operation(started.ID).results(), want) {
		t.Errorf("the replacement says %v, want %v", admin.operation(started.ID).results(), want)
	}
	web.endsJob(job.ID, 0)
	admin.waitForResult(running.ID, "succeeded")

	r := admin.nori("", "app", "run", "blog/migrate", "--json")
	f := parseFailure(t, r.stderr)
	if r.exitCode != exitConflict {
		t.Errorf("app run exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if f.Code != "operation-running" {
		t.Errorf("app run printed the code %q, want operation-running", f.Code)
	}
	if f.Operation != started.ID {
		t.Errorf("app run printed the operation %q, want %q", f.Operation, started.ID)
	}
	if got := web.containersOf(job.ID); got != 2 {
		t.Errorf("the job had %d containers, want only the two from before", got)
	}

	release()
	admin.waitForResult(started.ID, "succeeded")
	next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(next.ID, "running")
	if got := web.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
		t.Errorf("once the replacement ended, the job receives %q, want the new value", got)
	}
}

func TestJobGetsTheNewestValueAfterSeveralReplacements(t *testing.T) {
	t.Parallel()
	const newest = "newest walrus"
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	started, job := admin.startsJobWithSecret(web, "run")
	for _, value := range []string{newSecretValue, newest} {
		if r := admin.replaceSecret("PASSWORD", value); r.exitCode != 0 {
			t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
		}
	}
	web.endsJob(job.ID, 1) // however it ends
	admin.waitForResult(started.ID, "failed")

	next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(next.ID, "running")
	if got := web.variablesInSecrets(job.ID)["A"]; got != newest {
		t.Errorf("the next run receives %q, want the newest value", got)
	}

	// The run that has the newest value goes on with it too.
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	web.endsJob(job.ID, 0)
	admin.waitForResult(next.ID, "succeeded")
	if got := web.valuesInPodman(); !slices.Equal(got, []string{newest, newest}) {
		t.Errorf("Podman has the values %q, want what the job received", got)
	}
	last := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(last.ID, "running")
	if got := web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue, newSecretValue}) {
		t.Errorf("Podman has the values %q, want only the one of now", got)
	}
}

func TestJobThatRunsWithoutTheSecretDoesNotGetItAgain(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	job := admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
	web.holdsJobs()
	started := readJSON[appOperation](admin, "app", "change", "blog/migrate", "--run", "--remove-variable", "A", "--no-wait")
	admin.waitForStep(started.ID, "running")
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	web.endsJob(job.ID, 0)
	admin.waitForResult(started.ID, "succeeded")

	next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(next.ID, "running")
	if got := web.valuesInPodman(); len(got) != 0 {
		t.Errorf("Podman has the values %q, want none, because the job does not use a secret anymore", got)
	}
}

// The machine has the value of the run only once it begins to start the job.
func TestJobGetsTheNewValueAgainIfItsRunWasInterrupted(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	started, job := i.admin.startsJobWithSecret(i.web, "run")
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.endsJob(job.ID, 0)
	i.admin.waitForResult(started.ID, "succeeded")
	before := i.web.containersOf(job.ID)

	release := i.web.holdsChecks() // before the machine looks at the job
	next := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
	i.web.waitForRecord(next.ID, `"allowed":true`)
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	if got := i.web.variablesInSecrets(job.ID)["A"]; got != secretValue {
		t.Errorf("before the run began, the job has %q, want what it received the last time", got)
	}
	i.agent = i.web.startAgent("agent")
	i.admin.waitForStep(next.ID, "running")
	if got := i.web.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
		t.Errorf("the job receives %q, want the new value", got)
	}

	// Once it runs, the job goes on without anyone.
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.endsJob(job.ID, 0)
	i.web.startAgent("agent")
	i.admin.waitForResult(next.ID, "succeeded")
	if got := i.web.containersOf(job.ID); got != before+1 {
		t.Errorf("the job had %d containers, want one more than %d, because it ran once", got, before)
	}
	if got := i.web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue, newSecretValue}) {
		t.Errorf("Podman has the values %q, want only the new one", got)
	}
}

func TestJobsOfAnOfflineMachineAreOutdatedUntilTheyAreApplied(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	db := newMachine(t, "5.4.2")
	agent := db.join(admin, "db")
	admin.createSecret("blog/PASSWORD", secretValue)
	uses := []string{"--machine", "db", "--job", "-e", "A=" + asSecret("PASSWORD")}
	idle := admin.createdApp("blog/idle", uses...)
	busy := admin.createdApp("blog/busy", uses...)
	db.holdsJobs()
	running := readJSON[appOperation](admin, "app", "run", "blog/busy", "--no-wait")
	admin.waitForStep(running.ID, "running")
	agent.stop()
	admin.waitForMachine("db", false)

	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != exitOffline {
		t.Errorf("secret replace exited with %d, want %d: %s", r.exitCode, exitOffline, r.stderr)
	}
	r := admin.replaceSecret("PASSWORD", newSecretValue, "--skip-offline")
	want := "Replaced the secret PASSWORD of the project blog:\n" +
		"  busy on db: outdated. It did not get the new value. To give it that, apply it again: nori app apply blog/busy\n" +
		"  idle on db: outdated. It did not get the new value. To give it that, apply it again: nori app apply blog/idle\n"
	if r.exitCode != 0 {
		t.Errorf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if r.stdout != want {
		t.Errorf("secret replace printed %q, want %q", r.stdout, want)
	}

	db.startAgent("agent")
	admin.waitForMachine("db", true)
	db.endsJob(busy.ID, 0)
	admin.waitForResult(running.ID, "succeeded")
	for _, job := range []app{idle, busy} { //nolint:paralleltest // the cases share a server
		t.Run(job.Name, func(t *testing.T) {
			admin, db := admin.in(t), db.in(t)
			name, containers := "blog/"+job.Name, db.containersOf(job.ID)
			got := readJSON[outdatedApp](admin, "app", "show", name)
			if want := []string{"PASSWORD"}; !slices.Equal(got.Outdated, want) {
				t.Errorf("%s has the outdated secrets %q, want %q", name, got.Outdated, want)
			}
			if got.State != "finished" {
				t.Errorf("%s is %s, want finished", name, got.State)
			}
			if got := db.variablesInSecrets(job.ID)["A"]; got != secretValue {
				t.Errorf("%s has %q, want nobody to have sent it anything", name, got)
			}
			admin.changed("apply", name)
			if got := db.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
				t.Errorf("once it is applied again, %s has %q, want the new value", name, got)
			}
			if got := db.containersOf(job.ID); got != containers {
				t.Errorf("%s had %d containers, want still %d, because applying a job does not run it", name, got, containers)
			}
			found := readJSON[outdatedApp](admin, "app", "show", name)
			if len(found.Outdated) != 0 {
				t.Errorf("once it is applied again, %s has the outdated secrets %q, want none", name, found.Outdated)
			}
			if len(found.Drift) != 0 {
				t.Errorf("once it is applied again, %s has the drift %+v, want none", name, found.Drift)
			}
		})
	}
}
