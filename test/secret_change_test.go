package test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestChangedAppReceivesItsSecrets(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/OLD", secretValue)
	admin.createSecret("blog/NEW", "another "+secretValue)
	created := admin.createdApp("blog/web", "-e", "KEPT="+asSecret("OLD"), "-e", "A="+asSecret("OLD"),
		"--secret-file", "OLD:/run/kept", "--secret-file", "OLD:/run/changed:mode=0400", "--secret-file", "OLD:/run/removed")
	before := web.secretsOfPodman()

	admin.changed("change", "blog/web", "-e", "A=a "+asSecret("NEW"), "--secret-file", "NEW:/run/changed",
		"--secret-file", "NEW:/run/new", "--remove-secret-file", "/run/removed")
	if got, want := web.variablesInSecrets(created.ID), map[string]string{"KEPT": secretValue, "A": "a another " + secretValue}; !maps.Equal(got, want) {
		t.Errorf("the app receives the variables %q, want %q", got, want)
	}
	const owner = " uid=0,gid=0,mode=0444"
	files := map[string]string{"/run/kept" + owner: secretValue, "/run/changed" + owner: "another " + secretValue, "/run/new" + owner: "another " + secretValue}
	if got := web.filesInSecrets(created.ID); !maps.Equal(got, files) {
		t.Errorf("the app receives the files %q, want %q", got, files)
	}
	after := web.secretsOfPodman()
	if len(after) != 5 {
		t.Errorf("Podman has the secrets %q, want five", after)
	}
	if slices.ContainsFunc(after, func(name string) bool { return slices.Contains(before, name) }) {
		t.Errorf("Podman has the secrets %q, want none of the ones from before the change: %q", after, before)
	}

	admin.changed("change", "blog/web", "-e", "KEPT=no", "--remove-secret-file", "/run/kept")
	uses := map[string][]string{}
	for _, s := range admin.secrets("blog") {
		uses[s.Name] = s.Apps
	}
	if len(uses["OLD"]) != 0 {
		t.Errorf("the secret OLD has the apps %q, want none", uses["OLD"])
	}
	if want := []string{"web"}; !slices.Equal(uses["NEW"], want) {
		t.Errorf("the secret NEW has the apps %q, want %q", uses["NEW"], want)
	}
	if r := admin.nori("", "secret", "delete", "blog/OLD", "--yes"); r.exitCode != 0 {
		t.Errorf("once no app uses it, secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestSecretFileThatTheAppDoesNotHaveIsNotRemoved(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	r := admin.change("change", "blog/web", "--remove-secret-file", "/run/nothing", "--json")
	if got, want := parseFailure(t, r.stderr), "--remove-secret-file names a file with a secret that the app does not have"; got.Error != want {
		t.Errorf("printed %q, want %q", got.Error, want)
	}
	if now := admin.appNow(); *now.Revision != *created.Revision {
		t.Errorf("the revision is %+v, want %+v", now.Revision, created.Revision)
	}
}

func TestChangeWithASecretThatDoesNotExistChangesNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	unit := web.unitOfApp(created.ID)
	for name, test := range map[string]struct {
		arguments []string
		location  string
	}{
		"in a variable":       {[]string{"-e", "A=" + asSecret("NOBODY")}, "body.document.variables.A"},
		"in a file":           {[]string{"--secret-file", "NOBODY:/run/a"}, "body.document.secret_files[0].secret"},
		"in the health check": {[]string{"--health-cmd", "check " + asSecret("NOBODY")}, "body.document.health_check.test"},
		"in the entrypoint":   {[]string{"--entrypoint", "run", "--entrypoint", asSecret("NOBODY")}, "body.document.entrypoint[1]"},
		"in the command":      {[]string{"--", asSecret("NOBODY")}, "body.document.command[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := admin.in(t)
			refused := parseFailure(t, admin.change("change", "blog/web", append([]string{"--json"}, test.arguments...)...).stderr)
			if want := "secret-not-found"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if now := admin.appNow(); *now.Revision != *created.Revision {
				t.Errorf("the revision is %+v, want %+v", now.Revision, created.Revision)
			}
			if got := web.in(t).unitOfApp(created.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
		})
	}
}

func TestChangeUsesASecretUntilItGoesBack(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/OLD", secretValue)
	admin.createSecret("blog/NEW", "another "+secretValue)
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("OLD"), "--secret-file", "OLD:/run/a")
	before := web.secretsOfPodman()
	deleted := func(name string) string {
		t.Helper()
		r := admin.nori("", "secret", "delete", "blog/"+name, "--yes", "--json")
		if r.exitCode == 0 {
			return ""
		}
		return parseFailure(t, r.stderr).Code
	}

	web.failsToRunAppsWith("BAD=1")
	release := web.holdsStarts()
	started := readJSON[appOperation](admin, "app", "change", "blog/web", "-e", "BAD=1", "-e", "A="+asSecret("NEW"), "--remove-secret-file", "/run/a", "--no-wait")
	admin.waitForStep(started.ID, "starting")
	for _, name := range []string{"OLD", "NEW"} {
		if got, want := deleted(name), "in-use"; got != want {
			t.Errorf("during the change, deleting %s has the code %q, want %q", name, got, want)
		}
	}
	release()
	waitUntil(t, "the change goes back", func() bool { return admin.operation(started.ID).Result == "undone" })

	if got, want := web.variablesInSecrets(created.ID), map[string]string{"A": secretValue}; !maps.Equal(got, want) {
		t.Errorf("after it went back, the app receives the variables %q, want %q", got, want)
	}
	if got, want := web.filesInSecrets(created.ID), map[string]string{"/run/a uid=0,gid=0,mode=0444": secretValue}; !maps.Equal(got, want) {
		t.Errorf("after it went back, the app receives the files %q, want %q", got, want)
	}
	if got := web.secretsOfPodman(); !slices.Equal(got, before) {
		t.Errorf("Podman has the secrets %q, want the ones from before: %q", got, before)
	}
	if got := deleted("NEW"); got != "" {
		t.Errorf("after it went back, deleting the new secret has the code %q", got)
	}
	if got, want := deleted("OLD"), "in-use"; got != want {
		t.Errorf("after it went back, deleting the old secret has the code %q, want %q", got, want)
	}
}

// The agent has no secret without the server, so all that it needs has to be on the
// machine before it stops the app.
func TestAgentGivesSecretsToAChangedAppWithoutTheServer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	i.admin.createSecret("blog/TOKEN", "walrus-8")
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web")
	release := i.web.makesSystemd("reloads-held")
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "-e", "A="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a",
		"--health-cmd", "check "+asSecret("TOKEN"), "--no-wait")
	exposesSecrets(t, created.ID)
	waitUntil(t, "systemd has to read the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
	i.stopsBothSides()
	i.web.restartsMachine(release) // otherwise the container from before runs, and the agent waits for the server
	// An agent that something kills while it writes the record leaves a part of it, which
	// has the unit too.
	record := filepath.Join(filepath.Dir(i.web.agentFile()), "operations", started.ID, "record.json")
	if content, err := os.ReadFile(record); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(content), "walrus-8") {
		t.Fatal("the record does not have the unit that it needs")
	} else if err := os.WriteFile(record+"-1662682173", content, 0o600); err != nil {
		t.Fatal(err)
	}

	i.web.startAgentOffline()
	i.web.waitForRecord(started.ID, `"outcome"`)
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != secretValue {
		t.Errorf("without the server, the app receives %q, want %q", got, secretValue)
	}
	if got := len(i.web.filesInSecrets(created.ID)); got != 1 {
		t.Errorf("without the server, the app receives %d files, want 1", got)
	}
	if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
		t.Errorf("without the server, the app is %+v, want it to run", state)
	}
	unit := i.web.unitOfApp(created.ID)
	if want := `check walrus-8\"]`; !strings.Contains(unit, want) {
		t.Errorf("without the server, the health check does not have its secret:\n%s", unit)
	}
	if want := "walrus-7"; strings.Contains(unit, want) {
		t.Errorf("without the server, something else has a secret:\n%s", unit)
	}

	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
	waitUntilForgotten(t, filepath.Dir(i.web.agentFile()))
	if files, err := os.ReadDir(filepath.Dir(record)); err != nil {
		t.Fatal(err)
	} else if len(files) != 1 {
		t.Errorf("the agent keeps the files %v, want only the record", files)
	}
}
