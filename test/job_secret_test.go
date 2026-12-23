package test

import (
	"maps"
	"slices"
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
