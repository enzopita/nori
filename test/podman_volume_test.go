package test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// starts returns how many times an app that counts them started, according to what it
// keeps, or why it does not answer.
func (m *podmanMachine) starts(of app) string {
	m.t.Helper()
	answer, err := m.fetch(of, "http://localhost:8080")
	if err != nil {
		return err.Error()
	}
	return answer
}

func TestPodmanVolumeKeepsTheDataOfAnApp(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		image appImage
		args  []string
	}{
		"that the document names":  {appImage{command: []string{"count", "/data"}}, []string{"--volume", "data:/data"}},
		"that the image declares":  {appImage{command: []string{"count", "/data"}, volume: "/data"}, nil},
		"that both of them have":   {appImage{command: []string{"count", "/data"}, volume: "/data/"}, []string{"--volume", "data:/data"}},
		"in a folder in a folder":  {appImage{command: []string{"count", "/data/db"}, volume: "/data"}, []string{"--volume", "data:/data/db"}},
		"in a folder that is deep": {appImage{command: []string{"count", "/var/lib/data"}}, []string{"--volume", "data:/var/lib/data"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", test.image)
			created := admin.createdApp("blog/db", append(test.args, "--image", image)...)
			if got := m.starts(created); got != "1" {
				t.Errorf("the app started %s times, want 1", got)
			}

			m.run("systemctl", "--user", "restart", appPrefix+created.ID)
			waitUntil(t, "the app has what it kept", func() bool { return m.starts(created) == "2" })
			var want []string
			for _, volume := range created.Volumes {
				want = append(want, volumePrefix+volume.ID+" "+volume.Folder)
			}
			// Podman gives a volume without a name to a folder of the image that has none.
			mounts := strings.Split(m.inspect(created, `{{range .Mounts}}{{.Name}} {{.Destination}}{{"\n"}}{{end}}`), "\n")
			slices.Sort(want)
			slices.Sort(mounts)
			if !slices.Equal(mounts, want) {
				t.Errorf("the container has the volumes %q, want %q", mounts, want)
			}
		})
	}
}

func TestPodmanVolumeIsSharedOnlyInItsProject(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}})
	for _, test := range []struct{ name, starts string }{
		{"blog/web", "1"},
		{"blog/worker", "2"}, // it finds what the other one wrote
		{"shop/web", "1"},
	} {
		created := admin.createdApp(test.name, "--image", image, "--volume", "data:/data")
		if got := m.starts(created); got != test.starts {
			t.Errorf("%s finds that it started %s times, want %s", test.name, got, test.starts)
		}
	}
}

func TestPodmanVolumesOfAnAppThatWasNotCreatedAreNotKept(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}, volume: "/image"})
	release := registry.hold()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", image, "--volume", "mine:/a", "--volume", "taken:/b", "--no-wait")
	taken := volumePrefix + started.Volumes[1].ID
	m.run("podman", "volume", "create", taken)
	t.Cleanup(func() {
		if _, err := m.try("podman", "volume", "rm", taken); err != nil {
			t.Errorf("the volume of someone else is gone: %v", err)
		}
	})

	release()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	ended := admin.operation(started.ID)
	if want := "the volume " + taken + ", which Nori did not create"; ended.Result != "failed" || !strings.Contains(ended.Reason, want) {
		t.Errorf("the operation has %s because %q, want failed and %q", ended.Result, ended.Reason, want)
	}
	if found := m.traces(m.projects[0]); found != "" {
		t.Errorf("the machine has this, want nothing:\n%s", found)
	}
	if volumes := admin.volumes(); len(volumes) != 0 {
		t.Errorf("the server has the volumes %+v, want none", volumes)
	}
}

func TestPodmanVolumeIsDeletedWithItsData(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}})
	created := admin.createdApp("blog/db", "--image", image, "--volume", "data:/data")
	name := volumePrefix + created.Volumes[0].ID
	folder := strings.TrimSpace(m.run("podman", "volume", "inspect", "--format", "{{.Mountpoint}}", name))

	// No command removes an app yet.
	m.run("systemctl", "--user", "stop", appPrefix+created.ID)
	data := s.cmd.Args[slices.Index(s.cmd.Args, "--data")+1]
	s.stop()
	changeData(t, data, `UPDATE apps SET removed_at = 100 WHERE id = ?`, created.ID)
	admin.startServer("--data", data, "--listen", s.address)
	admin.waitForMachine("web", true)

	m.run("podman", "create", "--name", m.name, "--volume", name+":/data", m.createImage(), "sleep", "infinity")
	r := admin.deleteVolume("blog/data", "--yes")
	if want := "is being used by the following container"; r.exitCode != exitNotDone || !strings.Contains(r.stderr, want) {
		t.Errorf("while another container has the volume, volume delete exited with %d and printed %q, want %d and %q", r.exitCode, r.stderr, exitNotDone, want)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Errorf("the data is gone: %v", err)
	}
	m.run("podman", "rm", m.name)
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the machine still has %s: %v", folder, err)
	}
	if left := m.volumesOf(m.projects[0]); len(left) != 0 {
		t.Errorf("the machine still has the volumes %v", left)
	}
}
