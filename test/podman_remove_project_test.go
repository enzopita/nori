package test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// servicesOf lists what systemd still knows of apps.
func (m *podmanMachine) servicesOf(apps ...app) string {
	m.t.Helper()
	command := []string{"--user", "list-units", "--all", "--plain", "--no-legend"}
	for i := range apps {
		command = append(command, appPrefix+apps[i].ID+"*")
	}
	return m.run("systemctl", command...)
}

func TestPodmanRemovedProjectLeavesNothing(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	counts := registry.push("2", appImage{command: []string{"count", "/data"}, volume: "/data"})
	web := admin.createdApp("blog/web", "--image", image, "--variable", "A=\uffff") // which needs a secret of Podman
	db := admin.createdApp("blog/db", "--image", counts, "--volume", "more:/more")
	admin.createSecret("blog/KEY", rand.Text()) // its own, because other tests look for theirs in the arguments of every program
	job := admin.createdApp("blog/migrate", "--job", "--image", image, "-e", "EXPECTED="+asSecret("KEY"), "--", "same", asSecret("KEY"))
	exposesSecrets(t, job.ID)
	other := admin.createdApp("shop/db", "--image", counts)
	admin.changed("stop", "blog/web")
	unmanaged := m.startService()
	running := func() string {
		return m.container(other) + m.run("podman", "container", "inspect", "--format", "{{.Id}} {{.State.Pid}}", unmanaged)
	}
	before := running()
	m.waitForImages(2)

	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
	if left := m.servicesOf(web, db, job); left != "" {
		t.Errorf("systemd still has:\n%s", left)
	}
	if left, err := filepath.Glob(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), appPrefix+job.ID+"*")); err != nil {
		t.Fatal(err)
	} else if len(left) != 0 {
		t.Errorf("the machine still has %q of the job, want nothing", left)
	}
	if now := running(); now != before {
		t.Errorf("the containers of the other project and of someone else were %q, and are %q", before, now)
	}
	if got := m.counted(other); got != "1" {
		t.Errorf("the app of the other project started %s times, want 1", got)
	}
	m.waitForImages(1) // the one that the other project has too
	waitUntilForgotten(t, m.data)
}

func TestPodmanProjectStaysWhileSomeoneElseUsesItsNetwork(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	m.run("podman", "run", "--detach", "--name", m.name, "--network", "nori-project-"+m.projects[0], m.createImage(), "sleep", "infinity")
	before := m.container(created)

	r := admin.removeProject("blog", "--yes")
	if r.exitCode != exitNotDone {
		t.Errorf("project remove exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if !strings.Contains(r.stderr, m.name) {
		t.Errorf("project remove printed %q, want it to say %q", r.stderr, m.name)
	}
	if now := m.container(created); now != before {
		t.Errorf("the container of the app was %q, and is %q", before, now)
	}

	m.run("podman", "rm", "--force", "--time", "0", m.name)
	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Errorf("without that container, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
}

func TestPodmanRemovalOfAProjectGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"stopping", "deleting"} {
		t.Run("while it is "+step, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, agent := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}, volume: "/data"})
			web, db := admin.createdApp("blog/web", "--image", image), admin.createdApp("blog/db", "--image", image)
			removing := readJSON[appOperation](admin, "project", "remove", "blog", "--yes", "--delete-volumes", "--no-wait")
			admin.waitForPart(removing.ID, "web", step)

			m.restartAgent(agent)
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(removing.ID).EndedAt != "" })
			if o := admin.operation(removing.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if left := m.traces(m.projects[0]) + m.servicesOf(web, db); left != "" {
				t.Errorf("the machine still has:\n%s", left)
			}
		})
	}
}
