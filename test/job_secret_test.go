package test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestJobReceivesItsSecretsEachTimeThatItRuns(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/OLD", secretValue)
	admin.createSecret("blog/NEW", "another "+secretValue)
	job := admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("OLD"), "--secret-file", "OLD:/run/a")
	check := func(when, value string) {
		t.Helper()
		if got, want := web.variablesInSecrets(job.ID), map[string]string{"A": value}; !maps.Equal(got, want) {
			t.Errorf("%s, the job receives the variables %q, want %q", when, got, want)
		}
		if got, want := web.filesInSecrets(job.ID), map[string]string{"/run/a uid=0,gid=0,mode=0444": value}; !maps.Equal(got, want) {
			t.Errorf("%s, the job receives the files %q, want %q", when, got, want)
		}
	}
	check("after it was created", secretValue)

	before := web.secretsOfPodman()
	admin.changed("run", "blog/migrate")
	check("after it ran again", secretValue)
	if got := web.secretsOfPodman(); !slices.Equal(got, before) {
		t.Errorf("after the job ran again, Podman has the secrets %q, want the same as before: %q", got, before)
	}

	admin.changed("change", "blog/migrate", "-e", "A="+asSecret("NEW"), "--secret-file", "NEW:/run/a")
	check("after a change that did not run it", "another "+secretValue)
	web.failsToRunApps()
	if r := admin.change("run", "blog/migrate"); r.exitCode != exitNotDone {
		t.Errorf("app run exited with %d, want %d", r.exitCode, exitNotDone)
	}
	check("after it failed", "another "+secretValue)
	if got := len(web.secretsOfPodman()); got != 2 {
		t.Errorf("Podman has %d secrets, want 2", got)
	}

	if r := admin.nori("", "secret", "delete", "blog/OLD", "--yes"); r.exitCode != 0 {
		t.Errorf("once the job does not use it, secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
	r := admin.nori("", "secret", "delete", "blog/NEW", "--yes", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "in-use"; got != want {
		t.Errorf("although no job runs, deleting its secret has the code %q, want %q", got, want)
	}
}

// Every other app here shares the volume and the secret of the job, and is changed and
// removed while the job runs.
func TestLongJobKeepsItsVolumeAndItsSecretWhileOtherAppsChange(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("blog/OTHER", "another "+secretValue)
	shared := []string{"--volume", "data:/data", "-e", "A=" + asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a"}
	admin.createdApp("blog/web", shared...)
	web.holdsJobs()
	job := readJSON[appOperation](admin, append([]string{"app", "create", "blog/migrate", "--image", "nginx:1.29", "--job", "--no-wait"}, shared...)...)
	admin.waitForStep(job.ID, "running")
	unit := web.unitOfApp(job.AppID)

	admin.changed("change", "blog/web", "-e", "A="+asSecret("OTHER"), "--remove-secret-file", "/run/a", "--remove-volume", "/data")
	admin.changed("go-back", "blog/web", "1")
	for _, action := range []string{"stop", "start", "restart", "remove"} {
		admin.changed(action, "blog/web")
	}
	admin.createdApp("blog/db", shared...)
	admin.changed("remove", "blog/db")

	if got := web.unitOfApp(job.AppID); got != unit {
		t.Errorf("after the other apps changed, the job has the unit\n%s\nwant it as it was:\n%s", got, unit)
	}
	if got := web.containersOf(job.AppID); got != 1 {
		t.Errorf("the job had %d containers, want 1", got)
	}
	if got, want := web.variablesInSecrets(job.AppID), map[string]string{"A": secretValue}; !maps.Equal(got, want) {
		t.Errorf("Podman has the variables %q for the job, want %q", got, want)
	}
	if got, want := web.filesInSecrets(job.AppID), map[string]string{"/run/a uid=0,gid=0,mode=0444": secretValue}; !maps.Equal(got, want) {
		t.Errorf("Podman has the files %q for the job, want %q", got, want)
	}
	if volumes := admin.volumes(); len(volumes) != 1 {
		t.Fatalf("the server has the volumes %+v, want one", volumes)
	} else if want := []string{"migrate"}; !slices.Equal(volumes[0].Apps, want) {
		t.Errorf("the volume is of the apps %q, want %q", volumes[0].Apps, want)
	}
	for _, args := range [][]string{{"volume", "delete", "blog/data"}, {"secret", "delete", "blog/PASSWORD"}} {
		r := admin.nori("", append(args, "--yes", "--json")...)
		if r.exitCode != exitConflict {
			t.Errorf("while the job runs, %s exited with %d, want %d", strings.Join(args, " "), r.exitCode, exitConflict)
		}
	}

	web.endsJob(job.AppID, 0)
	if o := admin.ended(job.ID); o.Result != "succeeded" {
		t.Errorf("the operation of the job has %s (%s), want succeeded", o.Result, o.Reason)
	}
	checkNoDrift(t, admin, "after the job ended")
}

// The machine makes the unit from the one that it has, because the server sends neither the
// document nor the secrets to run a job again.
func TestJobThatRunsAgainKeepsAllThatItsUnitHas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	job := admin.createdApp("blog/migrate", slices.Concat(
		[]string{"--job", "-e", "A=" + asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a", "--file", admin.personFile("a.conf", "level = info", 0o600) + ":/a.conf"},
		everyOption, []string{"--", "migrate", asSecret("PASSWORD")},
	)...)
	exposesSecrets(t, job.ID)
	unit := web.unitOfApp(job.ID)
	checkUnitHas(t, unit, "PodmanArgs=--rm=false", "Restart=no", "RemainAfterExit=yes", "StandardOutput=null", "StandardError=append:%t/"+appPrefix+job.ID+".errors")

	admin.changed("run", "blog/migrate")
	const mark = "LogOpt=tag="
	want := strings.Replace(unit, mark+job.LastRun.Operation+"\n", mark+admin.jobNow().LastRun.Operation+"\n", 1)
	if got := web.unitOfApp(job.ID); got != want {
		t.Errorf("the machine has the unit\n%s\nwant the same as before with another mark:\n%s", got, want)
	}
	if content, err := os.ReadFile(web.fileOfApp(job.ID)); err != nil {
		t.Fatal(err)
	} else if want := "level = info"; string(content) != want {
		t.Errorf("the config file has %q, want what it had, %q", content, want)
	}
	checkNoDrift(t, admin, "after it ran again")
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}
