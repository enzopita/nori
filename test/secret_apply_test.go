package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// startsWithSecrets starts a server and the machine web, with the app blog/web that
// receives secrets in every way.
func startsWithSecrets(t *testing.T) (admin, web *computer, created app) {
	t.Helper()
	_, admin, web = startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createsSecrets()
	created = admin.createdApp("blog/web", withSecrets...)
	exposesSecrets(t, created.ID)
	return admin, web, created
}

// losesSecrets deletes all the secrets of Podman, as a person would.
func (c *computer) losesSecrets() {
	c.t.Helper()
	for _, path := range c.secretsOfPodman() {
		if err := os.Remove(path); err != nil {
			c.t.Fatal(err)
		}
	}
}

func TestApplyingAgainGivesTheAppItsSecretsAgain(t *testing.T) {
	t.Parallel()
	admin, web, created := startsWithSecrets(t)
	before := web.secretsOfPodman()
	web.losesSecrets()
	web.editsUnit(created.ID, "check "+secretToken, "check nothing")

	admin.changed("apply", "blog/web")
	web.checkReceivesSecrets(created.ID)
	if after := web.secretsOfPodman(); len(after) != len(before) {
		t.Errorf("Podman has the secrets %q, want as many as before: %q", after, before)
	}
	if drift := admin.appNow().Drift; len(drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", drift)
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

// The test also fails if anything that nori prints or keeps has the value of a secret.
func TestDriftNamesWhereASecretGoesWithoutItsValue(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ from, to, want string }{
		"in a variable":       {",type=env,target=A", ",type=env,target=B", "Secret A,Secret B"},
		"in a file":           {"uid=0,gid=0", "uid=9,gid=0", "Secret /run/a"},
		"in the health check": {"check " + secretToken, "check " + secretToken + "-changed", "PodmanArgs"},
		"in the command":      {secretToken, secretToken + "-changed", "Exec"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, web, created := startsWithSecrets(t)
			web.editsUnit(created.ID, test.from, test.to)

			drift := admin.appNow().Drift
			if len(drift) != 1 {
				t.Fatalf("the app has the drift %+v, want one difference", drift)
			}
			if got, want := drift[0].Kind, "unit-changed"; got != want {
				t.Fatalf("the app has the drift %s, want %s", got, want)
			}
			if got, want := drift[0].Options, strings.Split(test.want, ","); !slices.Equal(got, want) {
				t.Errorf("the drift names %q, want %q", got, want)
			}
			if r := admin.nori("", "app", "show", "blog/web"); r.exitCode != 0 {
				t.Errorf("app show exited with %d: %s", r.exitCode, r.stderr)
			}
			if r := admin.change("restart", "blog/web"); r.exitCode != exitConflict {
				t.Errorf("app restart exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
		})
	}
}

func TestSecretIsInUseWhileItsAppIsAppliedAgain(t *testing.T) {
	t.Parallel()
	admin, web, created := startsWithSecrets(t)
	checkInUse := func(when string) {
		t.Helper()
		for _, secret := range admin.secrets("blog") {
			if !slices.Equal(secret.Apps, []string{"web"}) {
				t.Errorf("%s, the secret %s is used by %q, want web", when, secret.Name, secret.Apps)
			}
			r := admin.nori("", "secret", "delete", "blog/"+secret.Name, "--yes", "--json")
			if got, want := parseFailure(t, r.stderr).Code, "in-use"; got != want {
				t.Errorf("%s, deleting %s has the code %q, want %q", when, secret.Name, got, want)
			}
		}
	}
	release := web.holdsStarts()
	started := readJSON[appOperation](admin, "app", "apply", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "starting")
	checkInUse("while the app is applied again")
	release()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result == "succeeded" })
	checkInUse("after the app was applied again")

	admin.changed("change", "blog/web", "-e", "A=no", "--remove-secret-file", "/run/a", "--health-cmd", "check", "--remove-command")
	if got := web.secretsOfPodman(); len(got) != 0 {
		t.Errorf("once the app %s uses none, Podman has the secrets %q", created.ID, got)
	}
	admin.checkSecretsAreFree()
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

// The agent has no secret without the server, so all that it needs has to be on the
// machine before it replaces the unit.
func TestAgentAppliesAnAppWithSecretsAgainWithoutTheServer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("true")
	i.admin.createsSecrets()
	created := i.admin.createdApp("blog/web", append([]string{"--file", i.admin.personFile("x.conf", "whole", 0o600) + ":/x"}, withSecrets...)...)
	exposesSecrets(t, created.ID)
	i.web.losesSecrets()
	i.web.editsUnit(created.ID, "check "+secretToken, "check nothing")
	release := i.web.makesSystemd("reloads-held")
	started := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait")
	waitUntil(t, "systemd has to read the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
	i.stopsBothSides()

	i.web.restartsMachine(release) // otherwise the container from before runs, and the agent waits for the server
	i.web.startAgentOffline()
	i.web.waitForRecord(started.ID, `"outcome"`)
	i.web.checkReceivesSecrets(created.ID)
	if got, want := i.web.filesOfApps(), []string{"whole"}; !slices.Equal(got, want) {
		t.Errorf("without the server, the machine has files with %q, want %q", got, want)
	}
	if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
		t.Errorf("without the server, the app is %+v, want it to run", state)
	}

	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
	if drift := i.admin.appNow().Drift; len(drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", drift)
	}
	waitUntilForgotten(t, filepath.Dir(i.web.agentFile()))
}
