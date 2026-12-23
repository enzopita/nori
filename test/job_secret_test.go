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
	if content, err := os.ReadFile(web.fileOfApp(job.ID)); err != nil || string(content) != "level = info" {
		t.Errorf("the config file has %q (%v), want what it had", content, err)
	}
	checkNoDrift(t, admin, "after it ran again")
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}
