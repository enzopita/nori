package test

import (
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// What a machine says beside the state of an app if its Podman cannot list the containers.
const (
	reasonDamaged     = "podman-database-damaged"
	reasonUnavailable = "podman-unavailable"
	textDamaged       = " — Podman reports database damage. See “If Podman reports database damage” in the Nori guide."
	textUnavailable   = " — Podman could not list containers. Run nori doctor on web as nori."
)

// saysPrivate is what Podman says of something that is not for everyone who can see an app.
const saysPrivate = "Error: \x1b[2J the container " + privateName + " failed with 125"

const privateName = "secret-of-another-project"

// shownState is what the tools read of the state of an app.
type shownState struct {
	State    string
	Failures int
	Reason   string
	Drift    int
}

// states returns the state of each app that the list has, by its name.
func (c *computer) states() map[string]shownState {
	c.t.Helper()
	found := map[string]shownState{}
	apps := c.apps()
	for i := range apps {
		a := &apps[i]
		found[a.Project+"/"+a.Name] = shownState{a.State, a.Failures, a.Reason, len(a.Drift)}
	}
	return found
}

// checkStates compares the state of each app with the one that it has to have.
func checkStates(t *testing.T, got, want map[string]shownState) {
	t.Helper()
	for name, state := range want {
		if got[name] != state {
			t.Errorf("%s is %+v, want %+v", name, got[name], state)
		}
	}
}

func TestAppsSayWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	newMachine(t, "5.4.2").join(admin, "db")
	admin.createdApp("blog/web", "--machine", "web")
	failing := admin.createdApp("blog/api", "--machine", "web")
	admin.createdApp("blog/old", "--machine", "web")
	admin.changed("stop", "blog/old")
	admin.createdApp("blog/migrate", "--machine", "web", "--job")
	admin.createdApp("blog/db", "--machine", "db")
	web.failsToRunApps()
	if r := admin.createApp("blog/import", "--image", "nginx:1.29", "--machine", "web", "--job"); r.exitCode != exitNotDone {
		t.Fatalf("app create of a job that fails exited with %d: %s", r.exitCode, r.stderr)
	}
	web.endsApp(failing.ID, 4)
	healthy := map[string]shownState{
		"blog/web": {State: "running"}, "blog/api": {State: "restarting", Failures: 4}, "blog/old": {State: "stopped"},
		"blog/migrate": {State: "finished"}, "blog/import": {State: "failed"}, "blog/db": {State: "running"},
	}
	checkStates(t, admin.states(), healthy)

	repair := web.damagesPodman()
	checkStates(t, admin.states(), map[string]shownState{
		"blog/web":     {State: "unknown", Reason: reasonDamaged},
		"blog/api":     {State: "restarting", Failures: 4, Reason: reasonDamaged},
		"blog/old":     {State: "stopped"},
		"blog/migrate": {State: "finished"},
		"blog/import":  {State: "failed"},
		"blog/db":      {State: "running"},
	})
	r := admin.nori("", "app", "list")
	if r.exitCode != 0 {
		t.Errorf("app list exited with %d: %s", r.exitCode, r.stderr)
	}
	checkLines(t, r.stdout,
		`^NAME +MACHINE +STATE +IMAGE +PORTS$`,
		`^blog/api +web +restarting \(failed 4 times\)`+textDamaged+` +nginx:1\.29 +-$`,
		`^blog/db +db +running +nginx:1\.29 +-$`,
		`^blog/import +web +failed +nginx:1\.29 +-$`,
		`^blog/migrate +web +finished +nginx:1\.29 +-$`,
		`^blog/old +web +stopped +nginx:1\.29 +-$`,
		`^blog/web +web +unknown`+textDamaged+` +nginx:1\.29 +-$`,
	)
	if m := admin.waitForMachine("web", true); m.Refusal != nil {
		t.Errorf("the machine is refused: %+v", m.Refusal)
	}

	repair()
	checkStates(t, admin.states(), healthy)
}

func TestAppShowSaysWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks       func(web *computer)
		reason, text string
	}{
		"because its database is damaged": {func(web *computer) { web.damagesPodman() }, reasonDamaged, textDamaged},
		"because nothing works anymore":   {func(web *computer) { web.breaksPodman(saysDamagedLater) }, reasonDamaged, textDamaged},
		"because a file is not readable":  {func(web *computer) { web.breaksPodman(saysDenied) }, reasonUnavailable, textUnavailable},
		"because of its configuration":    {func(web *computer) { web.breaksPodman(saysBadStorage) }, reasonUnavailable, textUnavailable},
		"because of something else":       {func(web *computer) { web.breaksPodman(saysPrivate) }, reasonUnavailable, textUnavailable},
		"because it does not answer":      {func(web *computer) { web.breaksPodmanFor(`ps\ *`, hangs) }, reasonUnavailable, textUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web")
			test.breaks(web)

			r := admin.nori("", "app", "show", "blog/web")
			if r.exitCode != 0 {
				t.Errorf("app show exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "State:    unknown" + test.text + "\n"; !strings.Contains(r.stdout, want) {
				t.Errorf("printed\n%s\nwant it to have %q", r.stdout, want)
			}
			if strings.Contains(r.stdout+r.stderr, privateName) {
				t.Errorf("printed what Podman said:\n%s%s", r.stdout, r.stderr)
			}
			now := admin.appNow()
			if want := "unknown"; now.State != want {
				t.Errorf("the app is %s, want %s", now.State, want)
			}
			if now.Reason != test.reason {
				t.Errorf("the app has the reason %q, want %q", now.Reason, test.reason)
			}
		})
	}
}

func TestAppThatPodmanCannotStartSaysWhy(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.breaksPodman(saysDamagedLater)

	for name, test := range map[string]struct { //nolint:paralleltest // the cases share a server
		becomes func()
		want    shownState
	}{
		"while systemd waits to try again": {
			func() { web.endsApp(created.ID, 7) }, shownState{State: "restarting", Failures: 7, Reason: reasonDamaged},
		},
		"while systemd has another service to start first": {
			func() { web.queuesApp(created.ID) }, shownState{State: "starting", Reason: reasonDamaged},
		},
		"once systemd gave up": {
			func() { web.givesUpApp(created.ID) }, shownState{State: "failed", Reason: reasonDamaged},
		},
	} {
		t.Run(name, func(t *testing.T) {
			test.becomes()
			if got := admin.in(t).states()["blog/web"]; got != test.want {
				t.Errorf("the app is %+v, want %+v", got, test.want)
			}
		})
	}
}

// Podman has to say how a job ended of which systemd says that it ended well.
func TestJobThatEndedWhilePodmanCannotSayHowIsUnknown(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ said, reason string }{
		"because its database is damaged": {saysDamaged, reasonDamaged},
		"because of something else":       {saysPrivate, reasonUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			started, _ := admin.startsJobWith(web, "run")
			repair := web.breaksPodmanFor(`ps\ *`, failsWith(test.said, 125))
			web.endsJob(started.AppID, 0)

			now := admin.jobNow()
			if now.State != "unknown" {
				t.Errorf("the job is %s, want unknown", now.State)
			}
			if now.Reason != test.reason {
				t.Errorf("the job has the reason %q, want %q", now.Reason, test.reason)
			}
			if o := admin.operation(started.ID); o.Result != "running" {
				t.Errorf("the operation has %s (%s), want it to go on until Podman answers", o.Result, o.Reason)
			}
			repair()
			if o := admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			shown := admin.jobNow()
			if shown.State != "finished" {
				t.Errorf("once Podman answers, the job is %s, want finished", shown.State)
			}
			if shown.Reason != "" {
				t.Errorf("once Podman answers, the job has the reason %q, want none", shown.Reason)
			}
		})
	}
}

func TestJobThatEndedWhilePodmanCannotSayHowIsStopped(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(web *computer){
		"because its database is damaged": func(web *computer) { web.damagesPodman() },
		"because it does not answer":      func(web *computer) { web.breaksPodmanFor(`ps\ --all\ --filter\ name=*`, hangs) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			started, _ := admin.startsJobWith(web, "run")
			breaks(web)
			web.endsJob(started.AppID, 0)
			waitUntil(t, "nori asks how the job ended", func() bool {
				return slices.ContainsFunc(web.askedOfPodman(), func(command string) bool { return strings.HasPrefix(command, "ps --all --filter name=") })
			})

			admin.changed("stop", "blog/migrate")
			if o := admin.operation(started.ID); o.Result != "cancelled" {
				t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
			}
			now := admin.jobNow()
			if now.State != "failed" {
				t.Errorf("the job is %s, want failed", now.State)
			}
			if now.Reason != "" {
				t.Errorf("the job has the reason %q, want none", now.Reason)
			}
		})
	}
}

// The server knows how the last time ended that it asked for, whatever ran the job since.
func TestJobThatSystemdRanHasNoReason(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job")
	web.asksSystemd("start", job.ID)
	web.damagesPodman()

	now := admin.jobNow()
	if now.State != "finished" {
		t.Errorf("the job is %s, want finished", now.State)
	}
	if now.Reason != "" {
		t.Errorf("the job has the reason %q, want none", now.Reason)
	}
	if got, want := kindsOf(now.Drift), []string{"started"}; !slices.Equal(got, want) {
		t.Errorf("the job has the drift %q, want %q", got, want)
	}
}

func TestDriftIsBesideWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.damagesPodman()
	web.editsUnit(created.ID, "[Container]", "[Container]\nMemory=1g")

	now := admin.appNow()
	if want := []string{"unit-changed"}; !slices.Equal(kindsOf(now.Drift), want) {
		t.Errorf("the app has the drift %+v, want %q", now.Drift, want)
	}
	if now.State != "unknown" {
		t.Errorf("the app is %s, want unknown", now.State)
	}
	if now.Reason != reasonDamaged {
		t.Errorf("the app has the reason %q, want %q", now.Reason, reasonDamaged)
	}
	if text, want := admin.nori("", "app", "show", "blog/web").stdout, "State:    unknown, with drift"+textDamaged+"\n"; !strings.Contains(text, want) {
		t.Errorf("app show printed\n%s\nwant it to have %q", text, want)
	}
}

func TestOfflineMachineSaysNothingOfItsPodman(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	admin.createdApp("blog/web")
	web.damagesPodman()
	agent.stop()
	admin.waitForMachine("web", false)
	if got, want := admin.states()["blog/web"], (shownState{State: "unknown"}); got != want {
		t.Errorf("the app is %+v, want %+v", got, want)
	}
}

func TestStatesAskPodmanOnceForTheWholeMachine(t *testing.T) {
	t.Parallel()
	const running = "ps --filter label=nori.app --format json"
	for name, test := range map[string]struct {
		becomes func(web *computer, ids []string)
		want    []string
	}{
		"with apps that run": {func(*computer, []string) {}, []string{running}},
		"with one that runs and one that ended by itself": {
			func(web *computer, ids []string) { web.endsApp(ids[0], 2) }, []string{running},
		},
		"with apps that ended by themselves": {
			func(web *computer, ids []string) {
				for _, id := range ids {
					web.endsApp(id, 2)
				}
			}, []string{listing},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			ids := []string{admin.createdApp("blog/web").ID, admin.createdApp("blog/api").ID}
			test.becomes(web, ids)
			web.forgetsAsked()
			admin.apps()
			if got := web.listings(); !slices.Equal(got, test.want) {
				t.Errorf("asked Podman for its containers with %q, want %q", got, test.want)
			}
		})
	}
}

func TestStatesOfWhatDoesNotRunAskPodmanNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	admin.createdApp("blog/migrate", "--job")
	web.forgetsAsked()
	admin.apps()
	if got := web.listings(); len(got) != 0 {
		t.Errorf("asked Podman for its containers with %q, want nothing", got)
	}
}

func TestReasonThatAMachineCannotSayIsNotShown(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"because no reason has the name":        `{"aaaaaaaaaaaa":{"state":"unknown","state_reason":"\u001b[2J"}}`,
		"because it does not say it":            `{"aaaaaaaaaaaa":{"state":"unknown"}}`,
		"because it knows how the app is":       `{"aaaaaaaaaaaa":{"state":"healthy","state_reason":"podman-unavailable"}}`,
		"because the app is stopped on purpose": `{"aaaaaaaaaaaa":{"state":"stopped","state_reason":"podman-unavailable"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, saysCreated, map[string]string{hostile.Apps: answer})
			created := admin.createdApp("blog/web")
			if created.State != "unknown" {
				t.Errorf("the app is %s, want unknown", created.State)
			}
			if created.Reason != "" {
				t.Errorf("the app has the reason %q, want none", created.Reason)
			}
		})
	}
}

func TestFailedInspectionIsNoDrift(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.createdApp("blog/api")
	web.breaksPodmanFor(`container\ inspect\ *`, failsWith(saysDamaged, 125))
	web.forgetsAsked()

	checkStates(t, admin.states(), map[string]shownState{"blog/web": {State: "running"}, "blog/api": {State: "running"}})
	inspections := slices.DeleteFunc(web.askedOfPodman(), func(asked string) bool { return !strings.HasPrefix(asked, "container inspect ") })
	if len(inspections) != 1 {
		t.Errorf("asked Podman for the containers with %q, want one question for both", inspections)
	}
}
