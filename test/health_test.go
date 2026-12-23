package test

import (
	"slices"
	"strings"
	"testing"
)

func TestAppWithAHealthCheckIsReadyOnceItPasses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		image func(web *computer)
		args  []string
	}{
		"with a check of its own":         {func(*computer) {}, []string{"--health-cmd", "curl --fail localhost"}},
		"with the check of its image":     {(*computer).hasImagesWithACheck, nil},
		"with one instead of its image's": {(*computer).hasImagesWithACheck, []string{"--health-cmd", "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			test.image(web)
			web.checksAppsWith("exit 1")
			// The commands below take longer than the 3 seconds that this nori gives by itself.
			started := readJSON[appOperation](admin, append([]string{"app", "create", "blog/web", "--image", "nginx:1.29", "--ready-timeout", "1m", "--no-wait"}, test.args...)...)
			waitUntil(t, "the check fails twice", func() bool { return web.checks() > 1 })
			if o := admin.operation(started.ID); o.Result != "running" {
				t.Errorf("before the check passed, the operation is %s (%s), want running", o.Result, o.Reason)
			}
			if got := admin.appNow().State; got != "starting" {
				t.Errorf("before the check passed, the app is %s, want starting", got)
			}

			web.checksAppsWith("")
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := admin.appNow().State; got != "healthy" {
				t.Errorf("once the check passed, the app is %s, want healthy", got)
			}
		})
	}
}

func TestAppWithoutAHealthCheckIsRunning(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasImagesWithACheck()
	web.checksAppsWith("exit 1")
	if got := admin.createdApp("blog/web", "--no-healthcheck"); got.State != "running" {
		t.Errorf("an app without the check of its image is %s, want running", got.State)
	}
	if got := web.checks(); got != 0 {
		t.Errorf("nori checked the app %d times, want never", got)
	}
}

func TestAppThatBecomesUnhealthyIsReportedAndGoesOn(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	created := admin.createdApp("blog/web", "--health-cmd", "true")

	web.findsApp(created.ID, "unhealthy")
	got := admin.appNow()
	if got.State != "unhealthy" {
		t.Errorf("the app is %s, want unhealthy", got.State)
	}
	if got.Failures != 0 {
		t.Errorf("the app failed %d times, want 0", got.Failures)
	}
	if list := admin.nori("", "app", "list").stdout; !strings.Contains(list, "  unhealthy  ") {
		t.Errorf("app list printed\n%s\nwant it to say unhealthy", list)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the first one", got)
	}
	web.findsApp(created.ID, "healthy")
	if got := admin.appNow().State; got != "healthy" {
		t.Errorf("once the check passes again, the app is %s, want healthy", got)
	}
}

func TestHealthCheckThatNeverPassesUndoesAChange(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	// The check prints a text that its script does not have. The real Podman never repeats
	// what a check prints, so this one says more than that.
	const printed = "said-by-the-check"
	web.checksAppsWith(`! grep -q BROKEN "$HOME/.config/containers/systemd/$3.container" || { echo said-by-the-"check" | tee /dev/stderr; exit 1; }`)
	before := admin.createdApp("blog/web", "--health-cmd", "true")

	r := admin.change("change", "blog/web", "--variable", "BROKEN=1", "--json")
	refused := checkFailure(t, r, "undone", "went back to the revision that it had", "its health check did not pass within 3s")
	now := admin.appNow()
	if now.State != "healthy" {
		t.Errorf("the app is %s, want healthy", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	for where, text := range map[string]string{
		"the command":           r.stderr,
		"the operation":         admin.nori("", "operation", "show", refused.Operation).stdout,
		"the audit log":         admin.nori("", "audit", "list", "--json").stdout,
		"the log of the server": s.stdout.String() + s.stderr.String(),
		"the log of the agent":  agent.stdout.String() + agent.stderr.String(),
	} {
		if strings.Contains(text, printed) {
			t.Errorf("%s has what the health check printed:\n%s", where, text)
		}
	}
}

func TestHealthCheckReachesPodmanAsItIsWritten(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	created := admin.createdApp("blog/web",
		"--health-cmd", `test "$HOME" = '/root' && echo 100% $${NAME}`, "--health-interval", "1m30s", "--health-timeout", "5s",
		"--health-start-period", "2m", "--health-retries", "5")

	// Quadlet reads one text between quotes, and systemd replaces %% and $$ with one.
	checkUnitHas(t, web.unitOfApp(created.ID),
		`PodmanArgs="--health-cmd=[\"/bin/sh\",\"-c\",\"test \\\"$$HOME\\\" = '/root' \\u0026\\u0026 echo 100%% $${NAME}\"]"`,
		"HealthInterval=1m30s", "HealthTimeout=5s", "HealthStartPeriod=2m0s", "HealthRetries=5")

	// A change keeps what it does not name.
	admin.changed("change", "blog/web", "--health-cmd", "true", "--health-interval", "10s")
	checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--health-cmd=[\"/bin/sh\",\"-c\",\"true\"]"`,
		"HealthInterval=10s", "HealthTimeout=5s", "HealthStartPeriod=2m0s", "HealthRetries=5")
	shown := admin.nori("", "app", "show", "blog/web").stdout
	if want := "Health check: CMD-SHELL true, every 10s, for at most 5s, after 2m, unhealthy after 5 failures\n"; !strings.Contains(shown, want) {
		t.Errorf("app show printed\n%s\nwant it to have %q", shown, want)
	}

	// The app does not do without a health check, so there is nothing to end.
	admin.changed("change", "blog/web", "--no-healthcheck=false")
	checkUnitHas(t, web.unitOfApp(created.ID), `PodmanArgs="--health-cmd=[\"/bin/sh\",\"-c\",\"true\"]"`,
		"HealthInterval=10s", "HealthTimeout=5s", "HealthStartPeriod=2m0s", "HealthRetries=5")

	admin.changed("change", "blog/web", "--no-healthcheck")
	unit := web.unitOfApp(created.ID)
	checkUnitHas(t, unit, "HealthCmd=none")
	if strings.Contains(unit, "HealthInterval") {
		t.Errorf("without a health check, the machine has the unit\n%s", unit)
	}
	admin.changed("change", "blog/web", "--no-healthcheck=false")
	if unit := web.unitOfApp(created.ID); strings.Contains(strings.ToLower(unit), "health") {
		t.Errorf("with the health check of its image, the machine has the unit\n%s", unit)
	}
}

// Podman gives a list with only a program to a shell, which an image does not need
// to have.
func TestHealthCheckOfAProgramHasNoShell(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ check, want string }{
		"without arguments": {`["CMD","/bin/100%"]`, `CMD /bin/100%%`},
		"with arguments":    {`["CMD","/bin/check"," a","b"]`, `[\"/bin/check\",\" a\",\"b\"]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			web.checksAppsWith("")
			document := `{"image":"nginx:1.29","health_check":{"test":` + test.check + `}}`
			waitForSuccess(t, admin, readAll(t, newTool(t, s).createWith("web", document)))

			checkUnitHas(t, web.unitOfApp(admin.appNow().ID), `PodmanArgs="--health-cmd=`+test.want+`"`)
		})
	}
}

// checkUnitHas checks that a unit has each of these lines.
func checkUnitHas(t *testing.T, unit string, lines ...string) {
	t.Helper()
	has := strings.Split(unit, "\n")
	for _, line := range lines {
		if !slices.Contains(has, line) {
			t.Errorf("the unit has no line %s:\n%s", line, unit)
		}
	}
}

func TestHealthCheckThatIsNotValidIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ check, location, reason string }{
		"with ${ and no name of a secret":      {`{"test":["CMD","hunter2${NAME"]}`, ".test", "without the name of a secret"},
		"with a NUL":                           {`{"test":["CMD-SHELL","hunter2\u0000"]}`, ".test", "NUL"},
		"without a kind":                       {`{"test":["hunter2"]}`, ".test", "CMD-SHELL with one text"},
		"without a program":                    {`{"test":["CMD"]}`, ".test", "CMD with a program"},
		"with an empty program":                {`{"test":["CMD","","hunter2"]}`, ".test", "CMD with a program"},
		"with a word of Podman as a program":   {`{"test":["CMD","None","hunter2"]}`, ".test", "needs its path"},
		"with a program alone with a space":    {`{"test":["CMD","/hunter2 b"]}`, ".test", "without arguments"},
		"with two texts for the shell":         {`{"test":["CMD-SHELL","a","hunter2"]}`, ".test", "CMD-SHELL with one text"},
		"with only a time":                     {`{"interval":"10s"}`, ".test", "needs a command to run"},
		"with a large text":                    {`{"test":["CMD","` + strings.Repeat("hunter2", 3000) + `"]}`, ".test", "more than 16 KiB"},
		"with a time without a unit":           {`{"test":["CMD","a"],"interval":"30"}`, ".interval", "such as 1m30s"},
		"with a time that is too short":        {`{"test":["CMD","a"],"timeout":"500ms"}`, ".timeout", "from 1 second"},
		"with a time that is too long":         {`{"test":["CMD","a"],"start_period":"25h"}`, ".start_period", "up to 1 day"},
		"with a time below zero":               {`{"test":["CMD","a"],"start_period":"-1s"}`, ".start_period", "up to 1 day"},
		"with too many retries":                {`{"test":["CMD","a"],"retries":1001}`, ".retries", "1000"},
		"that is disabled and has a command":   {`{"disabled":true,"test":["CMD","hunter2"]}`, "", "no other option"},
		"that is disabled and has an interval": {`{"disabled":true,"interval":"1s"}`, "", "no other option"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answered := readAll(t, newTool(t, s).createWith("web", `{"image":"nginx:1.29","health_check":`+test.check+`}`))
			refused := parseFailure(t, answered)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document.health_check" + test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(answered, test.reason) {
				t.Errorf("answered %q, want it to say %q", answered, test.reason)
			}
			if strings.Contains(answered, "hunter2") {
				t.Errorf("repeats the value: %s", answered)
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
