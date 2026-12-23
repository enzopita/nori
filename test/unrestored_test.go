package test

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// startsFailingChange changes the variable A of the app blog/web, and stops once the new
// container is about to start, whose health check never passes. The machine goes back a
// while after the test calls release.
func (c *computer) startsFailingChange(web *computer) (operation string, release func()) {
	c.t.Helper()
	web.checksAppsWith("exit 1")
	release = web.holdsStarts()
	operation = readJSON[appOperation](c, "app", "change", "blog/web",
		"--variable", "A=y\uffff", "--health-cmd", "false", "--no-wait").ID
	c.waitForStep(operation, "starting")
	return operation, release
}

// checkSaysUnrestored checks that an operation, and nori about it, say that an app does not
// have back what it had before a change, and what a person can do then.
func (c *computer) checkSaysUnrestored(o appOperation, name string) {
	c.t.Helper()
	if !o.Unrestored {
		c.t.Error("the operation does not say that the app does not have back what it had")
	}
	want := "the change of " + name + " did not work, and Nori could not give it back the revision that it had. " +
		"It can still have what the change gave it, until nori app apply " + name + " makes it as Nori recorded it again: "
	if refused := checkFailure(c.t, c.nori("", "operation", "watch", o.ID, "--json"), "failed"); !strings.HasPrefix(refused.Error, want) {
		c.t.Errorf("printed %q, want it to begin with %q", refused.Error, want)
	}
}

// The app then still has what the change gave it, which nobody recorded.
func TestAppThatCannotGoBackShowsWhatIsDifferent(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer) (repair func())
		drift  string
		value  string // of the variable A that the unit gives to the app
	}{
		"because its unit cannot be written":  {(*computer).keepsUnitsAsTheyAre, "unit-changed", "y\uffff"},
		"because its container does not stop": {func(web *computer) func() { return web.makesSystemd("stops-fail") }, "container-changed", "x\uffff"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			before := admin.createdApp("blog/web", "--variable", "A=x\uffff")
			operation, release := admin.startsFailingChange(web)
			repair := test.breaks(web)
			release()

			o := admin.ended(operation)
			if o.Result != "failed" || !strings.Contains(o.Reason, "Going back did not work either") {
				t.Errorf("the operation has %s (%s), want it failed, also to go back", o.Result, o.Reason)
			}
			admin.checkSaysUnrestored(o, "blog/web")
			now := admin.appNow()
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", now.Revision, before.Revision)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, []string{test.drift}) {
				t.Errorf("the app has the drift %v, want %s", got, test.drift)
			}
			if got := web.variablesInSecrets(before.ID)["A"]; got != test.value {
				t.Errorf("the unit gives the app %q, want %q", got, test.value)
			}

			repair()
			admin.changed("apply", "blog/web")
			if now := admin.appNow(); now.State != "running" || len(now.Drift) != 0 {
				t.Errorf("once it is applied again, the app is %s with the drift %+v, want it running as recorded", now.State, now.Drift)
			}
			if got := web.valuesInPodman(); !slices.Equal(got, []string{"x\uffff"}) {
				t.Errorf("Podman has the values %q, want only the one of the revision", got)
			}
		})
	}
}

func TestJobThatCannotGetItsUnitBackKeepsWhatItNeeds(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"after a change":                      {"change", "blog/migrate", "--variable", "B=1", "--volume", "data:/data"},
		"after a run that gives it a new one": {"run", "blog/migrate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startsStaleJob(t)
			reads, reloads := s.machine().makesSystemd("reloads-held"), s.machine().makesSystemd("reloads-fail")
			started := readJSON[appOperation](s.admin, append([]string{"app", args[0], "--no-wait"}, args[1:]...)...)
			waitUntil(t, "the job has another unit", func() bool { return s.machine().systemd().makesWait("reloads-held") })
			repair := s.machine().keepsUnitsAsTheyAre()
			reads()

			o := s.admin.ended(started.ID)
			if o.Result != "failed" || !strings.Contains(o.Reason, endsUnclean) {
				t.Errorf("the operation has %s (%s), want it failed without having cleaned up", o.Result, o.Reason)
			}
			if args[0] == "change" {
				s.admin.checkSaysUnrestored(o, "blog/migrate")
			}
			if got := kindsOf(s.admin.jobNow().Drift); !slices.Equal(got, []string{"unit-changed"}) {
				t.Errorf("the job has the drift %v, want its unit to be another one", got)
			}
			if got := s.machine().variablesInSecrets(s.job.ID)["A"]; got != newSecretValue {
				t.Errorf("the unit gives the job %q, want the new value", got)
			}

			repair()
			reloads()
			s.admin.changed("apply", "blog/migrate")
			if now := s.admin.jobNow(); len(now.Drift) != 0 {
				t.Errorf("once it is applied again, the job has the drift %+v, want none", now.Drift)
			}
			s.checkHas("once the job is applied again", newSecretValue, newSecretValue)
		})
	}
}

// keepsUnitsAsTheyAre makes the machine refuse to write a unit until the test calls undo.
func (c *computer) keepsUnitsAsTheyAre() (undo func()) {
	c.t.Helper()
	allow := func(mode os.FileMode) {
		c.t.Helper()
		if err := os.Chmod(c.systemd().units(), mode); err != nil {
			c.t.Fatal(err)
		}
	}
	allow(0o500)
	c.t.Cleanup(func() { allow(0o700) })
	return func() { allow(0o700) }
}
