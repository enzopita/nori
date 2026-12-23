package test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// unitOfApp is what the machine keeps about an app that it has.
func (c *computer) unitOfApp(id string) string {
	c.t.Helper()
	content, err := os.ReadFile(filepath.Join(c.systemd().quadlets(), appPrefix+id+".container"))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(content)
}

// startsWithMachine reports whether systemd starts an app when the machine starts,
// without the help of Nori.
func (c *computer) startsWithMachine(id string) bool {
	c.t.Helper()
	return strings.Contains(c.unitOfApp(id), "\n[Install]\nWantedBy=default.target\n")
}

// change runs nori app change, go-back, update-image, start, stop, restart or remove to its end.
func (c *computer) change(action, name string, args ...string) result {
	c.t.Helper()
	args = append([]string{"app", action, name}, args...)
	if action == "remove" {
		args = append(args, "--yes")
	}
	return c.operate(args...)
}

// argumentsOf are the ones that an action needs besides the name of the app.
var argumentsOf = map[string][]string{"change": {"--variable", "CHANGED=1"}, "go-back": {"1"}}

// changed is change, which has to work.
func (c *computer) changed(action, name string, args ...string) {
	c.t.Helper()
	if r := c.change(action, name, args...); r.exitCode != 0 {
		c.t.Fatalf("app %s exited with %d: %s", action, r.exitCode, r.stderr)
	}
}

// appNow returns the app blog/web as it is now.
func (c *computer) appNow() app {
	c.t.Helper()
	return readJSON[app](c, "app", "show", "blog/web")
}

func TestAppIsStoppedStartedAndRestarted(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		action, said, progress, state string
		startsWithMachine             bool
	}{
		{
			"stop", "Stopped the app blog/web on web. It stays stopped until someone starts it\n",
			"Stopping the container\n", "stopped", false,
		},
		{
			"start", "Started the app blog/web on web, and it is running\n",
			"Starting the container\nWaiting until the app is ready\n", "running", true,
		},
		{
			"restart", "Restarted the app blog/web on web, and it is running\n",
			"Stopping the container\nStarting the container\nWaiting until the app is ready\n", "running", true,
		},
	} {
		t.Run(step.action, func(t *testing.T) {
			admin := admin.in(t)
			web := web.in(t)
			r := admin.change(step.action, "blog/web")
			if r.exitCode != 0 {
				t.Fatalf("it exited with %d: %s", r.exitCode, r.stderr)
			}
			if r.stdout != step.said {
				t.Errorf("it printed %q, want %q", r.stdout, step.said)
			}
			if r.stderr != step.progress {
				t.Errorf("it showed the progress %q, want %q", r.stderr, step.progress)
			}
			now := admin.appNow()
			if now.State != step.state {
				t.Errorf("the app is %s, want %s", now.State, step.state)
			}
			if now.ID != created.ID {
				t.Errorf("the app has the ID %s, want %s", now.ID, created.ID)
			}
			if now.Revision == nil {
				t.Fatalf("the app has no revision")
			}
			if *now.Revision != *created.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *created.Revision)
			}
			if got := web.startsWithMachine(created.ID); got != step.startsWithMachine {
				t.Errorf("that the app starts with the machine is %t, want %t", got, step.startsWithMachine)
			}
		})
	}
}

func TestChangeThatIsAlreadySoWorks(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	since := web.systemd().appState(appPrefix + created.ID).Since

	admin.changed("start", "blog/web")
	if got := web.systemd().appState(appPrefix + created.ID).Since; got != since {
		t.Error("starting an app that was running started another container")
	}
	admin.changed("stop", "blog/web")
	admin.changed("stop", "blog/web")
	if state := admin.appNow().State; state != "stopped" {
		t.Errorf("the app that was stopped twice is %s, want stopped", state)
	}
	admin.changed("restart", "blog/web")
	if state := admin.appNow().State; state != "running" {
		t.Errorf("the stopped app that was restarted is %s, want running", state)
	}
}

func TestStoppedAppStaysStoppedWhenNoriRestarts(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")

	agent.stop()
	s.stop()
	admin.startServer("--data", data, "--listen", s.address)
	web.startAgent("agent")
	admin.waitForMachine("web", true)
	// Another app that the machine creates shows that it had the time.
	admin.createdApp("blog/later")
	if state := admin.appNow().State; state != "stopped" {
		t.Errorf("the app is %s, want stopped", state)
	}
	if web.startsWithMachine(created.ID) {
		t.Error("the app starts with the machine")
	}
}

func TestAppThatDoesNotBecomeReadyGoesOnBeingStarted(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"start", "restart"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			admin.changed("stop", "blog/web")
			web.failsToRunApps()

			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			if r.exitCode != exitNotDone {
				t.Errorf("app %s exited with %d, want %d", action, r.exitCode, exitNotDone)
			}
			refused := parseFailure(t, r.stderr)
			if want := "failed"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			for _, want := range []string{
				"the app blog/web did not become ready. Its machine goes on starting it, which nori app stop blog/web ends",
				"It ended by itself once, with the exit code 3",
			} {
				if !strings.Contains(refused.Error, want) {
					t.Errorf("printed %q, want it to say %q", refused.Error, want)
				}
			}
			failing := admin.appNow()
			if failing.State != "restarting" {
				t.Errorf("the app is %s, want restarting", failing.State)
			}
			if failing.Failures != 1 {
				t.Errorf("the app failed %d times, want 1", failing.Failures)
			}
			if !web.startsWithMachine(created.ID) {
				t.Error("the app does not start with the machine, although someone wants it to run")
			}

			admin.changed("stop", "blog/web")
			now := admin.appNow()
			if now.State != "stopped" {
				t.Errorf("the app is %s, want stopped", now.State)
			}
			if now.Failures != 0 {
				t.Errorf("the app failed %d times, want 0", now.Failures)
			}
		})
	}
}

func TestStartingAnAppThatIsRestartingTriesAtOnce(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.endsApp(created.ID, 7)

	admin.changed("start", "blog/web")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Failures != 0 {
		t.Errorf("the app failed %d times, want 0", now.Failures)
	}
}

func TestRevisionIsReadyOnceTheAppStartsWithIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunApps()
	if r := admin.createApp("blog/web", "--image", "nginx:1.29"); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	web.runsAppsAgain()

	admin.changed("start", "blog/web")
	started := admin.appNow()
	if started.State != "running" {
		t.Errorf("the app is %s, want running", started.State)
	}
	if started.Revision == nil {
		t.Fatal("there is no revision")
	}
	if started.Revision.Number != 1 {
		t.Errorf("the revision is %d, want 1", started.Revision.Number)
	}
	if !started.Revision.Ready {
		t.Error("the revision is not ready")
	}
}

func TestSecondOperationOnABusyAppIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()
	first := admin.startsApp()
	admin.waitForStep(first.ID, "downloading")
	start := len(admin.auditLog())

	var denied []entry
	for _, action := range []string{"change", "update-image", "start", "stop", "restart", "apply", "remove"} {
		t.Run(action, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running", refused.Code)
			}
			if refused.Operation != first.ID {
				t.Errorf("the operation is %q, want %s", refused.Operation, first.ID)
			}
			if want := http.StatusConflict; refused.Status != want {
				t.Errorf("the status is %d, want %d", refused.Status, want)
			}
			denied = append(denied, entry{User: "admin", AccessTokenName: "first", Action: action + "-app", Target: "blog/web", Result: "denied"})
		})
	}
	if text, want := admin.change("stop", "blog/web").stderr, "To follow that one: nori operation watch "+first.ID; !strings.Contains(text, want) {
		t.Errorf("app stop printed %q, want it to say %q", text, want)
	}
	checkEntries(t, admin.auditLog()[start:][:len(denied)], denied)

	release()
	if r := admin.nori("", "operation", "watch", first.ID); r.exitCode != 0 {
		t.Fatalf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.changed("stop", "blog/web")
	web.failsToRunApps()
	second := readJSON[appOperation](admin, "app", "start", "blog/web", "--no-wait")
	admin.waitForStep(second.ID, "checking")
	for _, action := range []string{"stop", "go-back"} { //nolint:paralleltest // the cases share a server
		t.Run(action+" while the app is starting", func(t *testing.T) {
			admin := admin.in(t)
			refused := parseFailure(t, admin.change(action, "blog/web", append(argumentsOf[action], "--json")...).stderr)
			if refused.Operation != second.ID {
				t.Errorf("it was refused because of the operation %q, want %s", refused.Operation, second.ID)
			}
		})
	}
}

// Two operations that arrive at the same time must not both believe that they are
// the first.
func TestOperationsThatArriveTogetherDoNotOverlap(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	start := len(admin.auditLog())

	const callers = 8
	results := make([]result, callers)
	var calling sync.WaitGroup
	for i := range results {
		calling.Go(func() { results[i] = admin.nori("", "app", "restart", "blog/web", "--no-wait", "--json") })
	}
	calling.Wait()
	accepted, refused := map[string]bool{}, map[string]bool{}
	for _, r := range results {
		if r.exitCode == 0 {
			accepted[parseJSON(t, r.stdout)["id"]] = true
			continue
		}
		busy := parseFailure(t, r.stderr)
		if busy.Code != "operation-running" {
			t.Errorf("the code is %q, want operation-running", busy.Code)
		}
		refused[busy.Operation] = true
	}
	for id := range refused {
		if !accepted[id] {
			t.Errorf("one was refused because of the operation %s, which was not accepted", id)
		}
	}
	for id := range accepted {
		waitUntil(t, "the operation ends", func() bool { return admin.operation(id).Result == "succeeded" })
	}
	running := ""
	for _, e := range admin.auditLog()[start:] {
		switch {
		case e.Result == "accepted" && running != "":
			t.Errorf("the operation %s was accepted while %s was running", e.Operation, running)
		case e.Result == "accepted":
			running = e.Operation
		case e.Result == "succeeded":
			running = ""
		}
	}
}

func TestChangingAnAppNeedsPermission(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		permission, project string
		actions             []string
		code                string
		exitCode            int
	}{
		"read over the project":         {"read", "blog", []string{"change", "go-back", "update-image", "start", "stop", "restart", "apply"}, "permission-denied", exitDenied},
		"operate over the project":      {"operate", "blog", []string{"start", "stop", "restart", "apply"}, "", 0},
		"operate, to change and remove": {"operate", "blog", []string{"change", "go-back", "update-image", "remove"}, "permission-denied", exitDenied},
		"admin over the project":        {"admin", "blog", []string{"change", "go-back", "update-image", "stop", "start", "restart", "apply", "remove"}, "", 0},
		"operate over another one":      {"operate", "shop", []string{"start", "stop", "restart", "apply"}, "project-not-found", exitFailure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			admin.createProject("shop")
			admin.createdApp("blog/web")
			client := signedInWith(t, admin.createProjectToken("client", test.permission, test.project), s)
			for _, action := range test.actions {
				t.Run(action, func(t *testing.T) {
					admin := admin.in(t)
					client := client.in(t)
					start := len(admin.auditLog())
					r := client.change(action, "blog/web", append(argumentsOf[action], "--json")...)
					if r.exitCode != test.exitCode {
						t.Errorf("exited with %d, want %d: %s", r.exitCode, test.exitCode, r.stderr)
					}
					logged := entry{User: "admin", AccessTokenName: "client", Action: action + "-app", Target: "blog/web"}
					if test.code != "" {
						if got := parseFailure(t, r.stderr).Code; got != test.code {
							t.Errorf("the code is %q, want %q", got, test.code)
						}
						logged.Result = "denied"
						checkEntries(t, admin.auditLog()[start:], []entry{logged})
						return
					}
					accepted, succeeded := logged, logged
					accepted.Operation = parseJSON(t, r.stdout)["id"]
					succeeded.Operation = accepted.Operation
					accepted.Result, succeeded.Result = "accepted", "succeeded"
					checkEntries(t, admin.auditLog()[start:], []entry{accepted, succeeded})
				})
			}
		})
	}
}

func TestOfflineMachineRefusesToChangeAnApp(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	created := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1") // so that there is something to go back to
	agent.stop()
	admin.waitForMachine("web", false)
	start := len(admin.auditLog())

	var denied []entry
	for _, action := range []string{"change", "go-back", "update-image", "start", "stop", "restart", "apply", "remove"} { //nolint:paralleltest // the cases share a server
		t.Run(action, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			if r.exitCode != exitOffline {
				t.Errorf("exited with %d, want %d", r.exitCode, exitOffline)
			}
			if got, want := parseFailure(t, r.stderr).Code, "machine-offline"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
			denied = append(denied, entry{User: "admin", AccessTokenName: "first", Action: action + "-app", Target: "blog/web", Result: "denied"})
		})
	}
	checkEntries(t, admin.auditLog()[start:], denied)

	// What was refused does not happen when the machine is back.
	web.startAgent("agent")
	admin.waitForMachine("web", true)
	admin.createdApp("blog/later")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.ID != created.ID {
		t.Errorf("the app has the ID %s, want %s", now.ID, created.ID)
	}
}

func TestMissingAppCannotBeChanged(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for _, action := range []string{"change", "go-back", "update-image", "start", "stop", "restart", "apply", "remove"} { //nolint:paralleltest // the cases share a server
		t.Run(action, func(t *testing.T) {
			admin := admin.in(t)
			if got, want := parseFailure(t, admin.change(action, "blog/nothing", append(argumentsOf[action], "--json")...).stderr).Code, "app-not-found"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
}

// Someone can give a container the name of the one of an app while the app is
// stopped. Starting the app would remove that container.
func TestAppDoesNotReplaceAContainerOfSomeoneElse(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1") // so that there is something to go back to
	admin.changed("stop", "blog/web")
	web.podmanLists([]byte(`[{"Names":["` + appPrefix + created.ID + `"],"Image":"nginx","State":"exited","Labels":null}]`))

	for _, action := range []string{"change", "go-back", "update-image", "start", "restart", "apply"} { //nolint:paralleltest // the cases share a server
		t.Run(action, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.change(action, "blog/web", append(argumentsOf[action], "--json")...)
			if r.exitCode != exitNotDone {
				t.Errorf("exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if want := "which Nori did not create and does not replace"; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
		})
	}
	if state := admin.appNow().State; state != "stopped" {
		t.Errorf("the app is %s, want stopped", state)
	}
}
