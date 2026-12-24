package test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCommandReceivesItsSecrets(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("blog/USER", "octo-7")
	entrypoint := []string{"/bin/run", "--as=" + asSecret("USER")}
	command := []string{"--password", asSecret("PASSWORD"), asSecret("USER") + ":" + asSecret("USER"), "$" + asSecret("PASSWORD")}

	args := append([]string{"--entrypoint", entrypoint[0], "--entrypoint", entrypoint[1], "--"}, command...)
	created := admin.createdApp("blog/web", args...)
	exposesSecrets(t, created.ID)
	// Quadlet reads one text between quotes, and systemd replaces %% and $$ with one.
	checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--entrypoint=[\"/bin/run\"]"`,
		`Exec="--as=octo-7" "--password" "walrus-7 \"quoted\" $$HOME %%s" "octo-7:octo-7" "$${PASSWORD}"`)
	if got := created.Document.Entrypoint; !slices.Equal(got, entrypoint) {
		t.Errorf("the document has the entrypoint %q, want it as it was written: %q", got, entrypoint)
	}
	if got := created.Document.Command; !slices.Equal(got, command) {
		t.Errorf("the document has the command %q, want it as it was written: %q", got, command)
	}
	for _, secret := range admin.secrets("blog") {
		if !slices.Equal(secret.Apps, []string{"web"}) {
			t.Errorf("the secret %s is used by %q, want web", secret.Name, secret.Apps)
		}
	}
	for _, name := range []string{"PASSWORD", "USER"} {
		if r := admin.nori("", "secret", "delete", "blog/"+name, "--yes", "--json"); parseFailure(t, r.stderr).Code != "in-use" {
			t.Errorf("deleting the secret %s printed %q, want it to be in use", name, r.stderr)
		}
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

func TestNoAppHasACommandWithASecretThatDoesNotExist(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ options, location string }{
		"in the command":    {`"command":["x","zebra${NOBODY}"]`, "body.document.command[1]"},
		"in the entrypoint": {`"entrypoint":["x","zebra${NOBODY}"]`, "body.document.entrypoint[1]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answered := readAll(t, newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`))
			refused := parseFailure(t, answered)
			if want := "secret-not-found"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(answered, "zebra") {
				t.Errorf("repeats the argument: %s", answered)
			}
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestSizeOfACommandWithSecretsHasALimit(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	largest := argumentOf("x", largestCommand/2)
	admin.createSecret("blog/LARGEST", largest)
	created := admin.createdApp("blog/web", "--", asSecret("LARGEST"), asSecret("LARGEST"))
	exposesSecrets(t, created.ID)
	checkUnitHas(t, web.unitOfApp(created.ID), `Exec="`+largest+`" "`+largest+`"`)

	for name, test := range map[string]struct {
		command  []string
		location string
	}{
		"one byte more in all": {[]string{asSecret("LARGEST"), asSecret("LARGEST") + "x"}, "body.document.command"},
		"one byte more in one": {[]string{"x", asSecret("LARGEST") + asSecret("LARGEST") + "xx"}, "body.document.command[1]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := admin.in(t)
			refused := parseFailure(t, admin.change("change", "blog/web", append([]string{"--json", "--"}, test.command...)...).stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if now := admin.appNow(); *now.Revision != *created.Revision {
				t.Errorf("the revision is %+v, want %+v", now.Revision, created.Revision)
			}
		})
	}
	waitUntilForgotten(t, filepath.Dir(web.agentFile()))
}

// If a program cannot run, Podman writes its name to the journal, and to the log of the
// app, which everyone with read sees.
func TestProgramWithASecretInItsNameIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	for name, test := range map[string]struct{ options, location string }{
		"in the entrypoint":                       {`"entrypoint":["${PASSWORD}"],"command":["x"]`, "body.document.entrypoint[0]"},
		"in a part of the entrypoint":             {`"entrypoint":["/zebra/${PASSWORD}/run","x"]`, "body.document.entrypoint[0]"},
		"in the entrypoint, after an escaped one": {`"entrypoint":["zebra$${PASSWORD}${PASSWORD}"]`, "body.document.entrypoint[0]"},
		"in the command, which is all":            {`"entrypoint":[],"command":["${PASSWORD}"]`, "body.document.command[0]"},
		"in a part of the command, which is all":  {`"entrypoint":[],"command":["/zebra/${PASSWORD}/run","x"]`, "body.document.command[0]"},
		"in the entrypoint of a job":              {`"job":true,"entrypoint":["/zebra/${PASSWORD}"]`, "body.document.entrypoint[0]"},
		"in the command of a job, which is all":   {`"job":true,"entrypoint":[],"command":["/zebra/${PASSWORD}"]`, "body.document.command[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`)
			checkRefusedOption(t, response, test.location, "the name of the program cannot have a secret", "zebra")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// Only the machine knows whether the image has an entrypoint, or the command begins with
// the program.
func TestCommandWithASecretInTheNameOfItsProgramChangesNothing(t *testing.T) {
	t.Parallel()
	named := []string{"--", "/bin/" + asSecret("PASSWORD"), "x"}
	for name, test := range map[string]struct {
		before []string // what the app was created with, or nil if there is none
		then   []string
	}{
		"creating an app":                {nil, append([]string{"app", "create", "blog/web", "--image", "nginx:1.30"}, named...)},
		"creating a job":                 {nil, append([]string{"app", "create", "blog/web", "--image", "nginx:1.30", "--job"}, named...)},
		"changing an app":                {[]string{}, append([]string{"app", "change", "blog/web", "--image", "nginx:1.30"}, named...)},
		"changing a job, and running it": {[]string{"--job"}, append([]string{"app", "change", "blog/web", "--image", "nginx:1.30", "--run"}, named...)},
		"updating the image of an app":   {named, []string{"app", "update-image", "blog/web"}},
		"updating the image of a job":    {append([]string{"--job"}, named...), []string{"app", "update-image", "blog/web"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			var before app
			if test.before != nil { // the image has an entrypoint until now, so the command only has arguments
				before = admin.createdApp("blog/web", test.before...)
			}
			if slices.Contains(test.before, "--") {
				exposesSecrets(t, before.ID)
			}
			traces, containers := web.traces(), web.containersOf(before.ID)
			web.downloadsWithoutEntrypoint()

			started := readJSON[appOperation](admin, slices.Insert(slices.Clone(test.then), 3, "--no-wait")...)
			o := admin.ended(started.ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "command[0]: the name of the program cannot have a secret"; !strings.Contains(o.Reason, want) {
				t.Errorf("the operation failed because %q, want it to say %q", o.Reason, want)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if got := web.containersOf(started.AppID); got != containers {
				t.Errorf("the app had %d containers, want %d", got, containers)
			}
			if test.before != nil {
				now := admin.appNow()
				if now.State != before.State {
					t.Errorf("the app is %s, want %s", now.State, before.State)
				}
				if *now.Revision != *before.Revision {
					t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
				}
			}
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
			checkNoSecretIn(t, web.home)
		})
	}
}

// Everything after the name of the program can have a secret, also what comes first in
// the command.
func TestArgumentsOfAProgramCanHaveASecret(t *testing.T) {
	t.Parallel()
	password := asSecret("PASSWORD")
	for name, test := range map[string]struct {
		written []string
		program string // as systemd reads it
	}{
		"with the entrypoint of the image":   {[]string{"--", password}, "/docker-entrypoint.sh"},
		"with an entrypoint of its own":      {[]string{"--entrypoint", "/bin/run", "--", password}, "/bin/run"},
		"without an entrypoint":              {[]string{"--entrypoint", "", "--", "/bin/run", password}, "/bin/run"},
		"after what looks like a secret":     {[]string{"--entrypoint", "/opt/$" + password + "/run", "--", password}, "/opt/$${PASSWORD}/run"},
		"after what looks like it, in a job": {[]string{"--job", "--entrypoint", "", "--", "/opt/$" + password + "/run", password}, "/opt/$${PASSWORD}/run"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", "walrus-7")
			created := admin.createdApp("blog/web", test.written...)
			exposesSecrets(t, created.ID)
			checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--entrypoint=[\"`+test.program+`\"]"`, `Exec="walrus-7"`)
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
		})
	}
}

// Only the machine has the value, so only it can find out.
func TestSecretThatNoCommandCanHaveChangesNothing(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			newTool(t, s).createSecretExactly(admin.createToken("tool", "admin"), "ODD", "walrus-7\u0080")
			var before app
			if action == "change" {
				before = admin.createdApp("blog/web")
			}
			traces := web.traces()

			started := readJSON[appOperation](admin, "app", action, "blog/web", "--image", "nginx:1.30", "--no-wait", "--", "run", asSecret("ODD"))
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			o := admin.operation(started.ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "command[1]: a secret in it has a character that systemd does not take"; !strings.Contains(o.Reason, want) {
				t.Errorf("the operation failed because %q, want it to say %q", o.Reason, want)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if action == "change" {
				now := admin.appNow()
				if now.State != before.State {
					t.Errorf("the app is %s, want %s", now.State, before.State)
				}
				if *now.Revision != *before.Revision {
					t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
				}
			}
			waitUntilForgotten(t, filepath.Dir(web.agentFile()))
			checkNoSecretIn(t, web.home)
		})
	}
}
