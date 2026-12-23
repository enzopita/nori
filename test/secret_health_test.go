package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// exposedWarning is what nori says before it puts secrets where every user of the
// machine can see them.
func exposedWarning(names string) string {
	return "Warning: every user of the machine can see the value of these secrets, because the entrypoint, the command or the health check has them: " + names + "\n"
}

// waitUntilForgotten waits until an agent, by the directory of its data, forgets what its
// operations did. Until then, it has a copy of the units.
func waitUntilForgotten(t *testing.T, data string) {
	t.Helper()
	records, err := filepath.Glob(filepath.Join(data, "operations", "*", "record.json"))
	if err != nil || len(records) == 0 {
		t.Fatalf("the agent has the records %q (%v), want one for each operation", records, err)
	}
	for _, record := range records {
		waitUntil(t, "the agent closes an operation", func() bool {
			content, err := os.ReadFile(record)
			return err == nil && strings.Contains(string(content), `"closed":true`)
		})
	}
}

func TestHealthCheckReceivesItsSecrets(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createSecret("blog/PASSWORD", secretValue)
	newTool(t, s).createSecretExactly(admin.createToken("tool", "admin"), "ODD", "'\r\n\\\u0080\uffff'"+asSecret("PASSWORD"))

	written := "check --password " + asSecret("PASSWORD") + asSecret("ODD") + " $" + asSecret("PASSWORD")
	created := admin.createdApp("blog/web", "--health-cmd", written)
	exposesSecrets(t, created.ID)
	// Quadlet reads one text between quotes, and systemd replaces %% and $$ with one.
	checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--health-cmd=[\"/bin/sh\",\"-c\",\"check --password `+
		`walrus-7 \\\"quoted\\\" $$HOME %%s'\\r\\n\\\\\\u0080\\uffff'$${PASSWORD} $${PASSWORD}\"]"`)
	if got, want := created.Document.Health.Test, []string{"CMD-SHELL", written}; !slices.Equal(got, want) {
		t.Errorf("the document has the health check %q, want it as it was written: %q", got, want)
	}
	for _, secret := range admin.secrets("blog") {
		if !slices.Equal(secret.Apps, []string{"web"}) {
			t.Errorf("the secret %s is used by %q, want web", secret.Name, secret.Apps)
		}
	}
	if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes", "--json"); parseFailure(t, r.stderr).Code != "in-use" {
		t.Errorf("deleting the secret printed %q, want it to be in use", r.stderr)
	}
}

// If the program of a health check cannot run, some versions of Podman write its name to
// the journal of the machine.
func TestHealthCheckWithASecretInTheNameOfItsProgramIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	for name, test := range map[string]string{
		"which is all of it":     `["CMD","${PASSWORD}"]`,
		"which is a part of it":  `["CMD","/zebra/${PASSWORD}/check","x"]`,
		"after an escaped one":   `["CMD","/zebra/$${PASSWORD}/${PASSWORD}","x"]`,
		"that no project has it": `["CMD","/zebra/${NOBODY}","x"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29","health_check":{"test":`+test+`}}`)
			checkRefusedOption(t, response, "body.document.health_check.test", "Give it the secret in an argument", "zebra")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestArgumentsOfAHealthCheckCanHaveASecret(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ written, want string }{
		"of a program":                         {`["CMD","/bin/check","${PASSWORD}"]`, `[\"/bin/check\",\"walrus-7\"]`},
		"of a program that looks like it":      {`["CMD","/opt/$${PASSWORD}/check","${PASSWORD}"]`, `[\"/opt/$${PASSWORD}/check\",\"walrus-7\"]`},
		"of the shell, also as the first word": {`["CMD-SHELL","${PASSWORD} x"]`, `[\"/bin/sh\",\"-c\",\"walrus-7 x\"]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			web.checksAppsWith("")
			admin.createSecret("blog/PASSWORD", "walrus-7")
			waitForSuccess(t, admin, readAll(t, newTool(t, s).createWith("web", `{"image":"nginx:1.29","health_check":{"test":`+test.written+`}}`)))
			created := admin.appNow()
			exposesSecrets(t, created.ID)
			checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--health-cmd=`+test.want+`"`)
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
		})
	}
}

// Podman runs with the command and the health check in its arguments, and the journal keeps
// the arguments of what writes to it. Podman writes its events there, the ID of a new
// container, and why it cannot start one.
func TestOnlyAnAppThatExposesASecretStartsWithoutTheJournal(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createSecret("blog/PASSWORD", secretValue)

	created := admin.createdApp("blog/web", "--health-cmd", "check $"+asSecret("PASSWORD"), "-e", "A="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a")
	errorsOf := "%t/" + appPrefix + created.ID + ".errors"
	silent := []string{
		"GlobalArgs=--events-backend=none", "StandardOutput=null", "StandardError=append:" + errorsOf,
		"ExecStopPost=-systemd-cat --identifier=podman cat " + errorsOf, "ExecStopPost=-truncate --size=0 " + errorsOf,
	}
	for _, line := range silent {
		if unit := web.unitOfApp(created.ID); strings.Contains(unit, line) {
			t.Errorf("without an exposed secret, the unit has %s:\n%s", line, unit)
		}
	}
	exposesSecrets(t, created.ID)
	admin.changed("change", "blog/web", "--health-cmd", "check "+asSecret("PASSWORD"))
	checkUnitHas(t, web.unitOfApp(created.ID), silent...)
	admin.changed("change", "blog/web", "--health-cmd", "check", "--", "run", asSecret("PASSWORD"))
	checkUnitHas(t, web.unitOfApp(created.ID), silent...)
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

func TestNoriWarnsBeforeItExposesASecret(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createSecret("blog/USER", secretValue)
	admin.createSecret("blog/PASSWORD", secretValue)
	exposed := []string{"--health-cmd", "check " + asSecret("USER") + asSecret("PASSWORD") + asSecret("USER")}
	hidden := []string{"-e", "A=" + asSecret("USER"), "--secret-file", "USER:/run/a", "--health-cmd", "check $" + asSecret("USER")}
	create := func(name string, args ...string) []string {
		return append([]string{"app", "create", name, "--image", "nginx:1.29", "--no-wait"}, args...)
	}
	change := func(args ...string) []string {
		return append([]string{"app", "change", "blog/web", "--no-wait"}, args...)
	}
	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		name    string
		args    []string
		exposes []string
	}{
		{"creating an app that exposes them", create("blog/web", exposed...), []string{"PASSWORD", "USER"}},
		{"changing something else in it", change("-e", "LEVEL=debug"), []string{"PASSWORD", "USER"}},
		{"changing its health check", change(hidden...), nil},
		{"changing it back", change(exposed...), []string{"PASSWORD", "USER"}},
		{"changing its command too", change(append(hidden, "--", "run", asSecret("PASSWORD"))...), []string{"PASSWORD"}},
		{"changing its entrypoint", change("--entrypoint", "run", "--entrypoint", asSecret("USER"), "--", "x"), []string{"USER"}},
		{"creating an app that hides them", create("blog/db", append(hidden, "--", "run", "$"+asSecret("USER"))...), nil},
	} {
		t.Run(step.name, func(t *testing.T) {
			admin := admin.in(t)
			web := web.in(t)
			want, exposes := "", len(step.exposes) != 0
			if exposes {
				want = exposedWarning(strings.Join(step.exposes, ", "))
			}
			r := admin.nori("", step.args...)
			if r.exitCode != 0 {
				t.Errorf("it exited with %d: %s", r.exitCode, r.stderr)
			}
			if !strings.HasPrefix(r.stderr, want) {
				t.Errorf("it printed %q, want it to begin with %q", r.stderr, want)
			}
			if strings.Contains(r.stderr, "Warning") != exposes {
				t.Errorf("that it warns is %t, want %t", strings.Contains(r.stderr, "Warning"), exposes)
			}
			started := admin.operation(strings.Fields(r.stdout)[2]) // The operation <ID> started
			if exposes {
				exposesSecrets(t, started.AppID)
			}
			if !slices.Equal(started.Exposed, step.exposes) {
				t.Errorf("the operation says that it exposes %q, want %q", started.Exposed, step.exposes)
			}
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
		})
	}
}

func TestNoAppHasAHealthCheckWithASecretThatDoesNotExist(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	create := []string{"blog/web", "--image", "nginx:1.29", "--health-cmd", "zebra " + asSecret("NOBODY")}
	r := admin.createApp(append(create, "--json")...)
	refused := parseFailure(t, r.stderr)
	if want := "secret-not-found"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if got, want := locationsOf(refused), []string{"body.document.health_check.test"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
	if strings.Contains(r.stderr, "zebra") {
		t.Errorf("repeats the health check: %s", r.stderr)
	}
	// The warning comes before the server hears of it.
	if r := admin.createApp(create...); !strings.HasPrefix(r.stderr, exposedWarning("NOBODY")) {
		t.Errorf("printed %q, want the warning first", r.stderr)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	if traces := web.traces(); len(traces) != 0 {
		t.Errorf("the machine has %v, want nothing", traces)
	}
}

func TestSizeOfAHealthCheckHasALimit(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	const most = 16 << 10
	largest := strings.Repeat("walrus-7", most/8)[len("check "):]
	admin.createSecret("blog/LARGEST", largest)
	admin.createSecret("blog/LARGER", largest+"x")

	created := admin.createdApp("blog/web", "--health-cmd", "check "+asSecret("LARGEST"))
	exposesSecrets(t, created.ID)
	checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--health-cmd=[\"/bin/sh\",\"-c\",\"check `+largest+`\"]"`)
	refused := parseFailure(t, admin.change("change", "blog/web", "--health-cmd", "check "+asSecret("LARGER"), "--json").stderr)
	if refused.Code != "invalid-request" {
		t.Errorf("one byte more printed the code %q, want invalid-request", refused.Code)
	}
	if got, want := locationsOf(refused), []string{"body.document.health_check.test"}; !slices.Equal(got, want) {
		t.Errorf("one byte more blames %q, want %q", got, want)
	}
	if now := admin.appNow(); *now.Revision != *created.Revision {
		t.Errorf("the revision is %+v, want %+v", now.Revision, created.Revision)
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}
