package test

import (
	"slices"
	"testing"
)

// whileNoriLooks runs a command that asks the machine how its apps are, and does something
// before the server has the answer, which is then an old one.
func (c *computer) whileNoriLooks(command func() result, happens func()) result {
	c.t.Helper()
	release := c.holdsNextLook()
	ran := make(chan result, 1)
	go func() {
		defer close(ran) // a command that fails the test gives no result
		ran <- command()
	}()
	waitUntil(c.t, "the server asks how the apps are", func() bool { return c.systemd().makesWait("look-held") })
	happens()
	release()
	return <-ran
}

// Nothing reaches the machine of a job that does not run, so only its answer can say that
// someone else runs the job.
func TestStoppingAJobThatSomeoneElseStartedMeanwhileIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	r := web.whileNoriLooks(
		func() result { return admin.change("stop", "blog/migrate", "--json") },
		func() {
			admin.changed("run", "blog/migrate")
			web.holdsJobs()
			web.asksSystemd("start", job.ID)
		},
	)
	if r.exitCode != exitConflict {
		t.Errorf("app stop exited with %d, want %d: %s", r.exitCode, exitConflict, r.stdout)
	}
	checkFailureSays(t, r, "drift", "nori app apply blog/migrate")
}

// The server keeps the new value before any machine can refuse it.
func TestSecretKeepsItsValueIfAnAppGotDriftMeanwhile(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	seen := admin.seenUses()
	r := web.whileNoriLooks(
		func() result { return admin.replaceSecret("PASSWORD", newSecretValue, "--json") },
		func() {
			admin.changed("restart", "blog/web")
			web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
		},
	)
	if r.exitCode != exitConflict {
		t.Errorf("secret replace exited with %d, want %d: %s", r.exitCode, exitConflict, r.stdout)
	}
	checkFailureSays(t, r, "drift", "nori app apply blog/web")
	if admin.seenUses() != seen {
		t.Error("the secret has another value, or other apps use it")
	}
	if got, want := web.valuesInPodman(), []string{secretValue}; !slices.Equal(got, want) {
		t.Errorf("Podman has the values %q, want %q", got, want)
	}
}
