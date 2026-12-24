package test

import (
	"slices"
	"strings"
	"testing"
)

// showsOutdated is what nori app show says of an app that may not have the value of now of
// PASSWORD.
const showsOutdated = "Outdated: Nori did not confirm that this app has the current value of PASSWORD"

// saysOutdated is why Nori does not change blog/web while it may not have the value of now of
// a secret.
const saysOutdated = "Nori did not confirm that the app blog/web has the current values of its secrets. " +
	"Check that the services it uses accept the current values, then run nori app apply blog/web before changing it"

// outdates replaces PASSWORD while the machine is offline. So its apps have the value from
// before once it is back.
func (i *interruption) outdates() {
	i.t.Helper()
	i.agent.stop()
	i.admin.waitForMachine("web", false)
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue, "--skip-offline"); r.exitCode != 0 {
		i.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	i.agent = i.web.startAgent("agent")
	i.admin.waitForMachine("web", true)
}

// hasOutdatedApp creates the app blog/web, which has an older value of PASSWORD and is at its
// second revision.
func (i *interruption) hasOutdatedApp() app {
	i.t.Helper()
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	i.admin.changed("change", "blog/web", "-e", "B=1")
	i.outdates()
	return created
}

func (i *interruption) checkOutdated(name string, want ...string) {
	i.t.Helper()
	if got := readJSON[outdatedApp](i.admin, "app", "show", name).Outdated; !slices.Equal(got, want) {
		i.t.Errorf("%s has the outdated secrets %q, want %q", name, got, want)
	}
}

// If the change did not work, going back would start the app with the value from before, which
// someone may have replaced because it leaked.
func TestOutdatedAppThatShouldRunIsNotChanged(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasOutdatedApp()
	before, unit, traces := i.admin.appNow(), i.web.unitOfApp(created.ID), i.web.traces()
	containers, downloads := i.web.containersOf(created.ID), i.web.downloads()

	for _, args := range [][]string{ //nolint:paralleltest // the cases share a server
		{"change", "-e", "B=2"},
		{"change", "--remove-variable", "A"}, // the only one with the secret
		{"change", "-e", "B=2", "--stay-after-failure"},
		{"change", "-e", "B=2", "--no-wait"},
		{"update-image"},
		{"update-image", "--no-wait"},
		{"go-back", "1"},
		{"go-back", "1", "--no-wait"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			admin := i.admin.in(t)
			start := len(admin.auditLog())
			r := admin.change(args[0], "blog/web", append(slices.Clone(args[1:]), "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "app-outdated" {
				t.Errorf("refused with the code %q, want app-outdated", refused.Code)
			}
			if refused.Status != 409 {
				t.Errorf("refused with the status %d, want 409", refused.Status)
			}
			if refused.Detail != saysOutdated {
				t.Errorf("refused because %q, want %q", refused.Detail, saysOutdated)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: args[0] + "-app", Target: "blog/web", Result: "denied"},
			})
		})
	}

	now := i.admin.appNow()
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	i.checkOutdated("blog/web", "PASSWORD")
	if got := i.web.unitOfApp(created.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
	if got := i.web.traces(); !slices.Equal(got, traces) {
		t.Errorf("the machine has %v, want what it had: %v", got, traces)
	}
	if got := i.web.containersOf(created.ID); got != containers {
		t.Errorf("the app had %d containers in all, want still %d", got, containers)
	}
	if got := i.web.downloads(); got != downloads {
		t.Errorf("the machine asked for %d images in all, want still %d", got, downloads)
	}
}

func TestOutdatedAppThatIsStartedAgainAndAgainIsNotChanged(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	i.web.failsToRunApps()
	if r := i.admin.change("change", "blog/web", "-e", "B=1"); r.exitCode != exitNotDone {
		t.Fatalf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	i.outdates()
	if state := i.admin.appNow().State; state != "restarting" {
		t.Fatalf("the app is %s, want restarting", state)
	}

	r := i.admin.change("change", "blog/web", "-e", "B=2", "--json")
	if r.exitCode != exitConflict {
		t.Errorf("app change exited with %d, want %d", r.exitCode, exitConflict)
	}
	if got := parseFailure(t, r.stderr).Detail; got != saysOutdated {
		t.Errorf("app change was refused because %q, want %q", got, saysOutdated)
	}
}

func TestOutdatedAppIsNotRefusedWhatChangesNothing(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasOutdatedApp()
	containers := i.web.containersOf(created.ID)

	for _, args := range [][]string{{"change", "-e", "B=1"}, {"go-back", "2"}} { //nolint:paralleltest // the cases share a server
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			r := i.admin.in(t).change(args[0], "blog/web", args[1:]...)
			if r.exitCode != 0 {
				t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "nothing changed"; !strings.Contains(r.stdout, want) {
				t.Errorf("printed %q, want it to say %q", r.stdout, want)
			}
		})
	}
	i.checkOutdated("blog/web", "PASSWORD")
	if got := i.web.containersOf(created.ID); got != containers {
		t.Errorf("the app had %d containers in all, want still %d", got, containers)
	}
}

// Whoever saw an older revision has to look at the app again first.
func TestOutdatedAppWithAnotherRevisionSaysThat(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasOutdatedApp()

	r := i.admin.change("change", "blog/web", "-e", "B=2", "--if-revision", created.ID+":1", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "revision-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

func TestOutdatedAppThatIsStoppedIsPreparedWithTheNewValue(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasOutdatedApp()
	i.admin.changed("stop", "blog/web")

	i.admin.changed("change", "blog/web", "-e", "B=2")
	now := i.admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	if now.Revision.Number != 3 {
		t.Errorf("the app has the revision %d, want 3", now.Revision.Number)
	}
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
		t.Errorf("the app receives %q, want the new value", got)
	}
	i.checkOutdated("blog/web")
}

func TestOutdatedJobIsChanged(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	job := i.admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
	i.outdates()
	i.checkOutdated("blog/migrate", "PASSWORD")

	i.admin.changed("change", "blog/migrate", "-e", "B=2")
	if got := i.web.variablesInSecrets(job.ID)["A"]; got != newSecretValue {
		t.Errorf("the job receives %q, want the new value", got)
	}
	i.checkOutdated("blog/migrate")
}

func TestUndoneChangeOfAnAppThatWasAppliedLeavesTheNewValue(t *testing.T) {
	t.Parallel()
	for name, isKilled := range map[string]bool{"at once": false, "after its agent was killed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasOutdatedApp()
			i.admin.changed("apply", "blog/web")
			i.web.failsToRunAppsWith("CHANGED=1")
			release := i.startsChange("change", created.ID)
			if isKilled {
				kill(i.agent.cmd)
				<-i.agent.exited
			}
			release()
			if isKilled {
				i.agent = i.web.startAgent("agent")
			}

			i.waitForEnd("undone")
			if state := i.admin.appNow().State; state != "running" {
				t.Errorf("the app is %s, want running", state)
			}
			if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
				t.Errorf("the app receives %q, want the new value", got)
			}
			i.checkOutdated("blog/web")
		})
	}
}
