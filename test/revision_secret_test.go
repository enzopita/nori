package test

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAppGoesBackToTheSecretsThatItUsed(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createsSecrets()
	admin.createSecret("blog/NEW", "another "+secretValue)
	created := admin.createdApp("blog/web", withSecrets...)
	exposesSecrets(t, created.ID)
	admin.changed("change", "blog/web", "-e", "A="+asSecret("NEW"), "--remove-secret-file", "/run/a", "--health-cmd", "check", "--remove-command")

	started := readJSON[appOperation](admin, "app", "go-back", "blog/web", "1", "--no-wait")
	for _, name := range []string{"PASSWORD", "TOKEN"} {
		if r := admin.nori("", "secret", "delete", "blog/"+name, "--yes", "--json"); parseFailure(t, r.stderr).Code != "in-use" {
			t.Errorf("while the app goes back, deleting %s printed %q, want it to be in use", name, r.stderr)
		}
	}
	waitUntil(t, "the app went back", func() bool { return admin.operation(started.ID).EndedAt != "" })
	o := admin.operation(started.ID)
	if o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if want := []string{"TOKEN"}; !slices.Equal(o.Exposed, want) {
		t.Errorf("the exposed secrets are %q, want %q", o.Exposed, want)
	}
	web.checkReceivesSecrets(created.ID)
	used := map[string][]string{}
	for _, secret := range admin.secrets("blog") {
		used[secret.Name] = secret.Apps
	}
	if want := map[string][]string{"NEW": {}, "PASSWORD": {"web"}, "TOKEN": {"web"}}; !maps.EqualFunc(used, want, slices.Equal) {
		t.Errorf("the secrets are used by %v, want %v", used, want)
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

func TestGoingBackToASecretThatIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		uses    []string // the arguments that use it
		then    []string // of the change that stops using it
		renewed bool     // whether another secret has the name since
	}{
		"in a variable":          {[]string{"-e", "A=" + asSecret("PASSWORD")}, []string{"-e", "A=x"}, false},
		"in a file":              {[]string{"--secret-file", "PASSWORD:/run/a"}, []string{"--remove-secret-file", "/run/a"}, false},
		"in a command":           {[]string{"--", "run", asSecret("PASSWORD")}, []string{"--", "run"}, false},
		"in a health check":      {[]string{"--health-cmd", "check " + asSecret("PASSWORD")}, []string{"--health-cmd", "check"}, false},
		"whose name another has": {[]string{"-e", "A=" + asSecret("PASSWORD")}, []string{"-e", "A=x"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("")
			admin.createSecret("blog/PASSWORD", secretValue)
			created := admin.createdApp("blog/web", test.uses...)
			exposesSecrets(t, created.ID) // in some of the cases
			admin.changed("change", "blog/web", test.then...)
			if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
				t.Fatalf("secret delete exited with %d: %s", r.exitCode, r.stderr)
			}
			if test.renewed {
				admin.createSecret("blog/PASSWORD", "another "+secretValue)
			}
			before, unit := admin.appNow(), web.unitOfApp(created.ID)

			r := admin.change("go-back", "blog/web", "1", "--json")
			if r.exitCode != exitFailure {
				t.Errorf("app go-back exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if want := "cannot-go-back"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if want := "the app cannot go back to its revision 1, and nothing changed: the secret PASSWORD, which it used, was deleted"; refused.Error != want {
				t.Errorf("printed %q, want %q", refused.Error, want)
			}
			if now := admin.appNow(); *now.Revision != *before.Revision {
				t.Errorf("the revision is %+v, want %+v", now.Revision, before.Revision)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
		})
	}
}

func TestUpdatedImageKeepsTheSecrets(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createsSecrets()
	created := admin.createdApp("blog/web", withSecrets...)
	exposesSecrets(t, created.ID)

	web.updatesTo(admin, version2)
	web.checkReceivesSecrets(created.ID)
	if got := admin.appNow().Revision.Number; got != 2 {
		t.Errorf("the app is at the revision %d, want 2", got)
	}
	for _, name := range []string{"PASSWORD", "TOKEN"} {
		if r := admin.nori("", "secret", "delete", "blog/"+name, "--yes", "--json"); parseFailure(t, r.stderr).Code != "in-use" {
			t.Errorf("deleting %s printed %q, want it to be in use", name, r.stderr)
		}
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

func TestNoriWarnsBeforeARevisionExposesASecret(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	created := admin.createdApp("blog/web", "--", "run", asSecret("PASSWORD"))
	exposesSecrets(t, created.ID)
	warning := exposedWarning("PASSWORD")

	if r := admin.change("go-back", "blog/web", "1"); !strings.HasPrefix(r.stderr, warning) {
		t.Errorf("app go-back printed %q, want it to start with %q", r.stderr, warning)
	}
	if r := admin.change("update-image", "blog/web"); !strings.HasPrefix(r.stderr, warning) {
		t.Errorf("app update-image printed %q, want it to start with %q", r.stderr, warning)
	}
	admin.changed("change", "blog/web", "--", "run")
	r := admin.change("go-back", "blog/web", "1")
	if r.exitCode != 0 {
		t.Errorf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if !strings.HasPrefix(r.stderr, warning) {
		t.Errorf("app go-back printed %q, want it to begin with %q", r.stderr, warning)
	}
	answered := admin.change("go-back", "blog/web", "2")
	if answered.exitCode != 0 {
		t.Errorf("going back to a revision that exposes nothing exited with %d: %s", answered.exitCode, answered.stderr)
	}
	if want := "Warning"; strings.Contains(answered.stderr, want) {
		t.Errorf("going back to a revision that exposes nothing printed %q, want it not to say %q", answered.stderr, want)
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}
