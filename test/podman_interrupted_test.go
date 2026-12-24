package test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// restartAgent kills the agent of the machine, and returns the one that starts after it.
func (m *podmanMachine) restartAgent(agent *process) *process {
	m.t.Helper()
	kill(agent.cmd)
	<-agent.exited
	return m.startAgent("agent", "--data", agent.cmd.Args[len(agent.cmd.Args)-1])
}

func TestPodmanOperationGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"downloading", "checking"} {
		t.Run("while it is "+step, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, agent := m.joinWithProjects("blog")
			registry := m.startRegistry()
			image := registry.push("1", appImage{command: []string{"serve", "hello"}})
			release := func() {}
			if step == "downloading" {
				release = registry.hold()
			}
			defer release()
			started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", image, "--no-wait")
			admin.waitLongerForStep(started.ID, step)
			startOf := func() string { return m.property(app{ID: started.AppID}, "InvocationID") }
			before := startOf()

			m.restartAgent(agent)
			release()
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if step == "checking" && startOf() != before {
				t.Error("the container started again, and it had not stopped")
			}
			created := readJSON[app](admin, "app", "show", "blog/web")
			if created.State != "running" {
				t.Errorf("the app is %s, want running", created.State)
			}
			if !strings.Contains(m.unitOf(created.ID), "[Install]\n") {
				t.Error("the app does not start with the machine")
			}
		})
	}
}

// holds keeps a test from removing the folder of holdSettings while another one writes there.
var holds sync.Mutex

// holdsStartOf makes systemd wait before it starts the container of the app with an ID,
// until the test calls release. systemd knows it from when it next reads its units. Nori
// refuses to start an app if someone changed only its service, so this changes the ones of
// all apps, and the others do not wait.
func (m *podmanMachine) holdsStartOf(id string) (release func()) {
	m.t.Helper()
	held, file := filepath.Join(m.t.TempDir(), appPrefix+id), m.holdSettings()
	holds.Lock()
	defer holds.Unlock()
	if err := errors.Join(
		os.WriteFile(held, nil, 0o600),
		os.MkdirAll(filepath.Dir(file), 0o700),
		os.WriteFile(file, []byte("[Service]\nExecStartPre=/bin/sh -c 'while [ -e "+filepath.Dir(held)+"/%N ]; do sleep 0.1; done'\n"), 0o600),
	); err != nil {
		m.t.Fatal(err)
	}
	return func() {
		m.t.Helper()
		if err := os.Remove(held); err != nil {
			m.t.Fatal(err)
		}
	}
}

// restartAgentDuringStart kills the agent while systemd starts an app, which release lets
// go on. It calls that once the next agent asked for the same start too, and returns whether
// the app comes from the start that the first agent asked for.
func (m *podmanMachine) restartAgentDuringStart(agent *process, starting app, release func()) (sameStart bool) {
	m.t.Helper()
	waitAtMost(m.t, operationPatience, "systemd starts the app", func() bool { return m.property(starting, "SubState") == "start-pre" })
	first := m.property(starting, "InvocationID")

	next := m.restartAgent(agent)
	waitAtMost(m.t, operationPatience, "the next agent asks for the app", func() bool {
		_, err := m.try("pgrep", "--parent", strconv.Itoa(next.cmd.Process.Pid), "--full", "systemctl --user start "+appPrefix+starting.ID)
		return err == nil
	})
	if state := m.property(starting, "SubState"); state != "start-pre" {
		m.t.Errorf("the service is %s when the next agent asks for the app, want it to start still", state)
	}
	release()
	waitAtMost(m.t, operationPatience, "the app runs", func() bool { return m.property(starting, "ActiveState") == "active" })
	return m.property(starting, "InvocationID") == first
}

func TestPodmanAppThatStillStartsWhenItsAgentIsBackStartsOnce(t *testing.T) {
	t.Parallel()
	for action, starts := range map[string]string{"create": "1", "start": "2", "restart": "2"} { // with the one of its creation
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, agent := m.joinWithProjects("blog")
			registry := m.startRegistry()
			arguments := []string{"--image", registry.push("1", appImage{command: []string{"count", "/data"}}), "--volume", "data:/data"}
			var release func()
			var started appOperation
			if action == "create" {
				releaseImage := registry.hold()
				defer releaseImage()
				started = readJSON[appOperation](admin, append([]string{"app", "create", "blog/web", "--no-wait"}, arguments...)...)
				release = m.holdsStartOf(started.AppID)
				releaseImage()
			} else {
				created := admin.createdApp("blog/web", arguments...)
				if action == "start" {
					admin.changed("stop", "blog/web")
				}
				release = m.holdsStartOf(created.ID)
				m.run("systemctl", "--user", "daemon-reload")
				started = readJSON[appOperation](admin, "app", action, "blog/web", "--no-wait")
			}

			web := app{ID: started.AppID}
			if !m.restartAgentDuringStart(agent, web, release) {
				t.Error("systemd started the app again, and the first start had not ended")
			}
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := m.counted(web); got != starts {
				t.Errorf("the app started %s times in all, want %s", got, starts)
			}
		})
	}
}

func TestPodmanAppIsNotStartedAgainAfterItsAgentWasKilled(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	for _, action := range []string{"restart", "start"} { //nolint:paralleltest // the cases share an app
		t.Run(action, func(t *testing.T) {
			whole := m // whose agent goes on after this case
			m, admin := m.in(t), admin.in(t)
			first := m.container(created)
			if action == "start" {
				admin.changed("stop", "blog/web")
			}
			started := readJSON[appOperation](admin, "app", action, "blog/web", "--no-wait")
			admin.waitForStep(started.ID, "checking")
			before := m.container(created)
			if before == "" {
				t.Errorf("app %s has no container", action)
			}
			if before == first {
				t.Errorf("app %s has the container %q, want another one than %q", action, before, first)
			}

			agent = whole.restartAgent(agent)
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("app %s has %s (%s), want succeeded", action, o.Result, o.Reason)
			}
			if now := m.container(created); now != before {
				t.Errorf("app %s went on with the container %q, want the one that it had started, %q", action, now, before)
			}
		})
	}
}

func TestPodmanOperationThatFailsAfterAnInterruptionLeavesNothing(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	release := registry.hold()
	defer release()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", image, "--no-wait")
	admin.waitLongerForStep(started.ID, "downloading")

	// What an agent leaves if it stops right before it writes down that the app exists.
	project, idRange := m.projects[0], strconv.Itoa(admin.projects()[0].IDRange)
	m.run("podman", "network", "create", "--opt", "isolate=strict", "--label", "nori.project="+project, "--label", "nori.id-range="+idRange, "nori-project-"+project)
	unit := fmt.Sprintf("[Container]\nImage=%s\nLabel=nori.app=%s\nLabel=nori.project=%s\nLabel=nori.id-range=%s\n", image, started.AppID, project, idRange)
	if err := os.MkdirAll(m.units(), 0o700); err != nil { // no app was created here yet
		t.Fatal(err)
	}
	if err := os.WriteFile(m.quadletOf(app{ID: started.AppID}), []byte(unit), 0o600); err != nil {
		t.Fatal(err)
	}
	registry.withdraw()
	m.restartAgent(agent)
	release()

	waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if traces := m.traces(project); traces != "" {
		t.Errorf("the machine still has:\n%s", traces)
	}
}
