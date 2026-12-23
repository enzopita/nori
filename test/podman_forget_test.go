package test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPodmanMachineThatWasForgottenKeepsWhatItHas(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}, volume: "/data"})
	forgotten := admin.createdApp("blog/db", "--image", image)
	unit, volume := appPrefix+forgotten.ID+".container", volumePrefix+forgotten.Volumes[0].ID
	before := m.container(forgotten)
	agent.stop()
	admin.waitForMachine("web", false)
	admin.forgetMachine()

	// The range of the project went to one of another server, which the machine joins.
	taken := admin.projects()[0].IDRange
	_, other := startServerWithProjects(t, fmt.Sprintf(`WITH RECURSIVE numbers (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM numbers LIMIT %d)
		INSERT INTO projects (id, name, id_range, removed_at) SELECT 'past-' || n, 'past-' || n, n, 100 FROM numbers`, taken))
	shop := other.createProject("shop")
	m.projects = append(m.projects, shop.ID)
	if shop.IDRange != taken {
		t.Fatalf("the project shop has the range %d, want %d", shop.IDRange, taken)
	}
	agent = m.join(other)
	refused := other.createApp("shop/db", "--image", image)
	for _, want := range []string{"same range of user IDs", unit, volume, "nori-project-" + m.projects[0]} {
		if refused.exitCode != exitNotDone {
			t.Errorf("app create exited with %d, want %d: %s", refused.exitCode, exitNotDone, refused.stderr)
		}
		if !strings.Contains(refused.stderr, want) {
			t.Errorf("app create printed %q, want it to say %q", refused.stderr, want)
		}
	}
	agent.stop()

	m.join(admin)
	listed := admin.containerNamed(appPrefix + forgotten.ID)
	if listed.Kind != "unmanaged" {
		t.Errorf("the container has the kind %q, want unmanaged", listed.Kind)
	}
	if listed.State != "running" {
		t.Errorf("the container is %s, want running", listed.State)
	}
	admin.createdApp("blog/db", "--image", image)
	r := admin.removeProject("blog", "--yes", "--delete-volumes")
	if r.exitCode != exitNotDone {
		t.Errorf("project remove exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if !strings.Contains(r.stderr, unit) {
		t.Errorf("project remove printed %q, want it to say %q", r.stderr, unit)
	}
	if now := m.container(forgotten); now != before {
		t.Errorf("the container of the forgotten app was %q, and is %q", before, now)
	}

	// As the guide says.
	m.run("systemctl", "--user", "stop", appPrefix+forgotten.ID)
	if err := os.Remove(filepath.Join(m.units(), unit)); err != nil {
		t.Fatal(err)
	}
	m.run("systemctl", "--user", "daemon-reload")
	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Errorf("without that app, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if left := m.volumesOf(m.projects[0]); !slices.Equal(left, []string{volume}) {
		t.Errorf("the machine has the volumes %v of the project, want only %s, which nobody confirmed", left, volume)
	}
}
