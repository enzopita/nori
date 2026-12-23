package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// notInUnits is a character that a unit cannot have, so a variable with it is a secret
// of Podman.
const notInUnits = "\uffff"

// starts returns how many times systemd started an app.
func (m *podmanMachine) starts(of app) int {
	m.t.Helper()
	return strings.Count("\n"+m.journal(appPrefix+of.ID), "\nStarted "+appPrefix+of.ID)
}

// answer returns what the app blog/web answers to itself.
func (m *podmanMachine) answer(of app) string {
	m.t.Helper()
	got, err := m.fetch(of, "http://web:8080")
	if err != nil {
		m.t.Errorf("the app does not answer: %v", err)
	}
	return got
}

// checkSecrets checks that each secret of the project blog is of the operation that
// made the revision of an app, and that there is one.
func (m *podmanMachine) checkSecrets(of app) {
	m.t.Helper()
	secrets := m.secretsOf(m.projects[0])
	if len(secrets) == 0 {
		m.t.Error("the machine has no secrets")
	}
	if slices.ContainsFunc(secrets, func(name string) bool { return !strings.Contains(name, of.Revision.Operation) }) {
		m.t.Errorf("the machine has the secrets %q, want only the ones of the operation %s", secrets, of.Revision.Operation)
	}
}

func TestPodmanChangeInterruptsTheAppOnce(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	first := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "first"}}),
		"--variable", "KEPT=1", "--variable", "SECRET=a"+notInUnits)
	container := m.container(first)

	admin.changed("change", "blog/web", "--image", registry.push("2", appImage{command: []string{"serve", "second"}}),
		"--variable", "ADDED=2", "--variable", "SECRET=b"+notInUnits)
	second := admin.appNow()
	if got := m.answer(second); got != "second" {
		t.Errorf("the app answers %q, want second", got)
	}
	m.checkEnvironment(second, map[string]string{"KEPT": "1", "ADDED": "2", "SECRET": "b" + notInUnits})
	m.checkSecrets(second)
	if now := m.container(second); now == container {
		t.Errorf("the app still has the container %q", now)
	}
	if got := m.starts(second); got != 2 {
		t.Errorf("systemd started the app %d times, want one for its creation and one for the change", got)
	}
	if by := m.property(second, "WantedBy"); by != "default.target" {
		t.Errorf("systemd starts the app with %q, want default.target", by)
	}

	admin.changed("change", "blog/web", "--variable", "ADDED=2")
	if got := m.starts(second); got != 2 {
		t.Errorf("after the same document again, systemd started the app %d times, want still 2", got)
	}
}

func TestPodmanAppGoesOnThroughAChangeThatIsCancelled(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	before := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "first"}}), "--variable", "SECRET=a"+notInUnits)
	container, unit := m.container(before), m.unitOf(before.ID)
	second := registry.push("2", appImage{command: []string{"serve", "second"}})
	release := registry.hold()
	defer release()
	args := []string{"app", "change", "blog/web", "--image", second, "--variable", "SECRET=b" + notInUnits}
	started := readJSON[appOperation](admin, append(args, "--no-wait")...)
	waitUntil(t, "Podman waits for the image", registry.makesWait)

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if now.Image != before.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
	}
	if got := m.container(now); got != container {
		t.Errorf("the app has the container %q, want still %q", got, container)
	}
	if got := m.answer(now); got != "first" {
		t.Errorf("the app answers %q, want first", got)
	}
	m.checkSecrets(before)
	if got := m.unitOf(before.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}

	release()
	if r := admin.operate(args...); r.exitCode != 0 {
		t.Fatalf("the change exited with %d after the one that was cancelled: %s", r.exitCode, r.stderr)
	}
	if got := m.answer(admin.appNow()); got != "second" {
		t.Errorf("the app answers %q, want second", got)
	}
}

func TestPodmanAppKeepsTheExactVersionOfItsImage(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "first"}, inIndex: true}))

	registry.push("1", appImage{command: []string{"serve", "moved"}, inIndex: true})
	admin.changed("change", "blog/web", "--variable", "A=1")
	now := admin.appNow()
	if now.Image != created.Image {
		t.Errorf("the app has the image %s, want still %s", now.Image, created.Image)
	}
	if got := m.answer(now); got != "first" {
		t.Errorf("the app answers %q, want first", got)
	}
	m.checkEnvironment(now, map[string]string{"A": "1"})
}

func TestPodmanChangeThatDoesNotWorkGoesBack(t *testing.T) {
	t.Parallel()
	checked := appImage{command: []string{"serve", "before"}, healthCheck: []string{"CMD", "/" + appProgram, "check"}, ofDocker: true}
	for name, test := range map[string]struct {
		before, after appImage
		state         string // before, and after going back
		reason        string
	}{
		"because it ends": {
			appImage{command: []string{"serve", "before"}},
			appImage{command: []string{"fail", "no such file"}},
			"running", "with the exit code 1",
		},
		"because its health check does not pass": {
			checked,
			appImage{command: []string{"serve", "after"}, healthCheck: checked.healthCheck, ofDocker: true},
			"healthy", "its health check did not pass within 15s",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, agent := m.joinWithProjects("blog")
			registry := m.startRegistry()
			before := admin.createdApp("blog/web", "--image", registry.push("1", test.before), "--variable", "SECRET=a"+notInUnits)
			unit := m.unitOf(before.ID)

			r := admin.change("change", "blog/web", "--image", registry.push("2", test.after), "--ready-timeout", "15s",
				"--variable", "BROKEN=1", "--variable", "SECRET=b"+notInUnits, "--json")
			checkFailure(t, r, "undone", "went back to the revision that it had, and it runs", test.reason)
			now := admin.appNow()
			if now.State != test.state {
				t.Errorf("the app is %s, want %s", now.State, test.state)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if got := m.answer(now); got != "before" {
				t.Errorf("the app answers %q, want before", got)
			}
			m.checkEnvironment(now, map[string]string{"SECRET": "a" + notInUnits})
			m.checkSecrets(before)
			if got := m.unitOf(before.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			for where, text := range map[string]string{
				"the error": r.stderr, "the audit log": admin.nori("", "audit", "list", "--json").stdout, "the log of the agent": agent.stderr.String(),
			} {
				if strings.Contains(text, checkSays) {
					t.Errorf("%s has what the health check printed:\n%s", where, text)
				}
			}
		})
	}
}

func TestPodmanAppStaysAtARevisionThatDoesNotWork(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	works := registry.push("1", appImage{command: []string{"serve", "hello"}})
	admin.createdApp("blog/web", "--image", works)

	r := admin.change("change", "blog/web", "--image", registry.push("2", appImage{command: []string{"fail", "no such file"}}),
		"--ready-timeout", "10s", "--stay-after-failure", "--json")
	checkFailure(t, r, "failed", "stays at it", "with the exit code 1")
	now := admin.appNow()
	if now.State != "restarting" {
		t.Errorf("the app is %s, want restarting", now.State)
	}
	if now.Revision.Number != 2 {
		t.Errorf("the app has the revision %d, want 2", now.Revision.Number)
	}
	if now.Revision.Ready {
		t.Error("the revision of the app is ready")
	}
	admin.changed("change", "blog/web", "--image", works)
	shown := admin.appNow()
	if shown.State != "running" {
		t.Errorf("after a change that works, the app is %s, want running", shown.State)
	}
	if shown.Revision.Number != 3 {
		t.Errorf("after a change that works, the app has the revision %d, want 3", shown.Revision.Number)
	}
	if m.answer(shown) != "hello" {
		t.Errorf("after a change that works, the app answers %q, want hello", m.answer(shown))
	}
}

func TestPodmanStoppedAppStaysStoppedThroughAChange(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "first"}}))
	admin.changed("stop", "blog/web")

	admin.changed("change", "blog/web", "--image", registry.push("2", appImage{command: []string{"serve", "second"}}), "--variable", "SECRET=a"+notInUnits)
	if now := m.container(created); now != "" {
		t.Errorf("the app that is stopped has the container %q", now)
	}
	if by := m.property(created, "WantedBy"); by != "" {
		t.Errorf("systemd starts the app that is stopped with %s", by)
	}
	admin.changed("start", "blog/web")
	now := admin.appNow()
	if got := m.answer(now); got != "second" {
		t.Errorf("the app answers %q, want second", got)
	}
	if !now.Revision.Ready {
		t.Error("the revision of the app is not ready")
	}
	m.checkSecrets(now)
}

func TestPodmanAppIsHealthyOnceTheCheckOfItsImagePasses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ofDocker bool
		state    string
		atLeast  time.Duration // that the app needs to be ready
	}{
		// The format of OCI has no place for a health check, so Podman does not find it.
		"in the format of Docker": {true, "healthy", 0},
		"in the format of OCI":    {false, "running", 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", appImage{
				command: []string{"serve", "hello"}, healthCheck: []string{"CMD", "/" + appProgram, "check"}, ofDocker: test.ofDocker,
			})
			start := time.Now()
			created := admin.createdApp("blog/web", "--image", image)
			if took := time.Since(start); took < test.atLeast {
				t.Errorf("the app was ready after %s, want at least %s", took, test.atLeast)
			}
			if created.State != test.state {
				t.Errorf("the app is %s, want %s", created.State, test.state)
			}
		})
	}
}

func TestPodmanAppThatBecomesUnhealthyIsNotRestarted(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{
		command: []string{"serve", "hello"}, healthCheck: []string{"CMD", "/" + appProgram, "check"}, ofDocker: true,
	}))
	container := m.container(created)
	becomes := func(want string) {
		t.Helper()
		waitAtMost(t, 30*time.Second, "the app is "+want, func() bool { return admin.appNow().State == want })
		if now := m.container(created); now != container {
			t.Errorf("the app that is %s has the container %q, want still %q", want, now, container)
		}
	}
	m.run("podman", "exec", appPrefix+created.ID, "/"+appProgram, "break")
	becomes("unhealthy")
	if log := m.inspect(created, "{{json .State.Health}}"); !strings.Contains(log, checkSays) {
		t.Errorf("Podman says %s, want what the health check printed, as the guide says", log)
	}
	m.run("podman", "exec", appPrefix+created.ID, "/"+appProgram, "mend")
	becomes("healthy")
}

// The images of the tests have no shell.
func TestPodmanHealthCheckReceivesItsArgumentsExactly(t *testing.T) {
	t.Parallel()
	written := `%h 100%% $HOME $$ $(id) "x" 'y' \ \\n $${NAME} , [ ]` + "\n[Service]\tnão há 👩‍👩‍👧\x01"
	for name, arguments := range map[string][]string{"with some": {"same", written}, "with none": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			s, admin, _ := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
			created := admin.createdApp("blog/web", "--image", image)

			document, err := json.Marshal(map[string]any{
				"image": image, "variables": map[string]string{"EXPECTED": written}, "ready_timeout": "20s",
				"health_check": map[string]any{"test": append([]string{"CMD", "/" + appProgram}, arguments...), "interval": "1s"},
			})
			if err != nil {
				t.Fatal(err)
			}
			response := newTool(t, s).send(http.MethodPut, "/api/v1/projects/blog/apps/web", "Bearer "+admin.createToken("tool", "admin"),
				strings.NewReader(fmt.Sprintf(`{"id":%q,"revision":%d,"document":%s}`, created.ID, created.Revision.Number, document)))
			answered := readAll(t, response)
			if response.StatusCode != http.StatusAccepted {
				t.Fatalf("the server answered %s: %s", response.Status, answered)
			}
			var started appOperation
			if err := json.Unmarshal([]byte(answered), &started); err != nil {
				t.Fatal(err)
			}
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s: %s", o.Result, o.Reason)
			}
			if got := admin.appNow().State; got != "healthy" {
				t.Errorf("the app is %s, want healthy", got)
			}
		})
	}
}

func TestPodmanAgentGoesBackWithoutTheServer(t *testing.T) {
	t.Parallel()
	for name, stopsApp := range map[string]bool{"after it was killed": false, "after the app stopped as well": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			s, admin, agent := m.joinWithProjects("blog")
			registry := m.startRegistry()
			created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "before"}}))
			started := readJSON[appOperation](admin, "app", "change", "blog/web", "--no-wait", "--ready-timeout", "15s",
				"--image", registry.push("2", appImage{command: []string{"fail", "no such file"}}))
			admin.waitForStep(started.ID, "checking")
			kill(agent.cmd)
			<-agent.exited
			s.stop()
			if stopsApp { // as when the machine restarts, before systemd starts anything
				m.run("systemctl", "--user", "stop", appPrefix+created.ID)
			}

			start(t, m.command(t.Context(), "agent", "--data", m.data))
			waitAtMost(t, operationPatience, "the agent ends the operation", func() bool {
				content, err := os.ReadFile(filepath.Join(m.data, "operations", started.ID, "record.json"))
				return err == nil && strings.Contains(string(content), `"outcome"`)
			})
			if got := m.answer(created); got != "before" {
				t.Errorf("without the server, the app answers %q, want before", got)
			}

			admin.startServerWith(s.cmd.Args[1:]...)
			waitAtMost(t, time.Minute, "the agent connects, and the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "undone" {
				t.Errorf("the operation has %s (%s), want undone", o.Result, o.Reason)
			}
			now := admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if *now.Revision != *created.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *created.Revision)
			}
		})
	}
}

// The backup says that the agent is in the middle of a change, which ended long ago.
func TestPodmanRestoredAgentLeavesTheAppAsItIs(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "first"}}))
	second := readJSON[appOperation](admin, "app", "change", "blog/web", "--no-wait",
		"--image", registry.push("2", appImage{command: []string{"serve", "second"}}))
	admin.waitForStep(second.ID, "checking") // which writes nothing for 10 seconds
	backup := t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(m.data)); err != nil {
		t.Fatal(err)
	}
	waitAtMost(t, operationPatience, "the change ends", func() bool { return admin.operation(second.ID).Result == "succeeded" })
	admin.changed("change", "blog/web", "--image", registry.push("3", appImage{command: []string{"serve", "third"}}))
	before := m.container(created)

	kill(agent.cmd)
	<-agent.exited
	s.stop()
	start(t, m.command(t.Context(), "agent", "--data", backup)).waitForMessage("not connected to the server")
	time.Sleep(3 * time.Second) // time to replace the container, if it did not wait
	if now := m.container(created); now != before {
		t.Errorf("the app runs in the container %q, want the one from before the backup was restored, %q", now, before)
	}
	if got := m.answer(created); got != "third" {
		t.Errorf("the app answers %q, want third", got)
	}
}
