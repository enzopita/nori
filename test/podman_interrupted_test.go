package test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
			admin.waitForStep(started.ID, step)
			startOf := func() string {
				return strings.TrimSpace(m.run("systemctl", "--user", "show", "--property=InvocationID", "--value", appPrefix+started.AppID))
			}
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

func TestPodmanAppIsNotStartedAgainAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	first := m.container(created)
	for _, action := range []string{"restart", "start"} {
		if action == "start" {
			admin.changed("stop", "blog/web")
		}
		started := readJSON[appOperation](admin, "app", action, "blog/web", "--no-wait")
		admin.waitForStep(started.ID, "checking")
		before := m.container(created)
		if before == "" || before == first {
			t.Errorf("app %s started the container %q, want another one than %q", action, before, first)
		}

		agent = m.restartAgent(agent)
		waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		if o := admin.operation(started.ID); o.Result != "succeeded" {
			t.Errorf("app %s has %s (%s), want succeeded", action, o.Result, o.Reason)
		}
		if now := m.container(created); now != before {
			t.Errorf("app %s went on with the container %q, want the one that it had started, %q", action, now, before)
		}
		first = before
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
	admin.waitForStep(started.ID, "downloading")

	// What an agent leaves if it stops right before it writes down that the app exists.
	project, idRange := m.projects[0], strconv.Itoa(admin.projects()[0].IDRange)
	m.run("podman", "network", "create", "--opt", "isolate=strict", "--label", "nori.project="+project, "--label", "nori.id-range="+idRange, "nori-project-"+project)
	unit := fmt.Sprintf("[Container]\nImage=%s\nLabel=nori.app=%s\nLabel=nori.project=%s\nLabel=nori.id-range=%s\n", image, started.AppID, project, idRange)
	if err := os.MkdirAll(m.units(), 0o700); err != nil { // no app was created here yet
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.units(), appPrefix+started.AppID+".container"), []byte(unit), 0o600); err != nil {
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
