package test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// counted returns how many times an app that counts them started, according to what it
// keeps, or why it does not answer.
func (m *podmanMachine) counted(of app) string {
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
			if got := m.counted(created); got != "1" {
				t.Errorf("the app started %s times, want 1", got)
			}

			m.run("systemctl", "--user", "restart", appPrefix+created.ID)
			waitUntil(t, "the app has what it kept", func() bool { return m.counted(created) == "2" })
			m.checkVolumes(created)
		})
	}
}

// The container has what the person put there, and Podman adds nothing for the image.
func TestPodmanPlaceThatAPersonFilledGetsNoVolumeForTheImage(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	inMemory := admin.createdApp("blog/in-memory", "--tmpfs", "/data",
		"--image", registry.push("1", appImage{command: []string{"count", "/data"}, volume: "/data"}))
	file := admin.createdApp("blog/file", "--file", admin.personFile("app.conf", "of the person", 0o600)+":/app.conf",
		"--image", registry.push("2", appImage{command: []string{"serve", "hello"}, volume: "/app.conf"}))

	for _, created := range []app{inMemory, file} {
		if len(created.Volumes) != 0 {
			t.Errorf("the app %s has the volumes %+v, want none", created.Name, created.Volumes)
		}
		m.checkVolumes(created)
	}
	if got := m.counted(inMemory); got != "1" {
		t.Errorf("the app in-memory started %s times, want 1", got)
	}
	if mounts := m.read(inMemory, "/proc/mounts"); !strings.Contains(mounts, "\ntmpfs /data tmpfs rw,") {
		t.Errorf("the app in-memory has %s, want /data in memory", mounts)
	}
	if got, want := m.read(file, "/app.conf"), "of the person"; got != want {
		t.Errorf("the app file reads %q in its config file, want %q", got, want)
	}
	if left := m.volumesOf(m.projects[0]); len(left) != 0 {
		t.Errorf("the machine has the volumes %v, want none", left)
	}
}

// checkVolumes checks that the container of an app has the volumes that the server says,
// and no others. Podman gives one without a name to a folder of the image that has none.
func (m *podmanMachine) checkVolumes(of app) {
	m.t.Helper()
	var want []string
	for _, volume := range of.Volumes {
		want = append(want, volumePrefix+volume.ID+" "+volume.Folder)
	}
	var mounts []string
	for line := range strings.Lines(m.inspect(of, `{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}} {{.Destination}}{{"\n"}}{{end}}{{end}}`)) {
		mounts = append(mounts, strings.TrimSpace(line))
	}
	slices.Sort(want)
	slices.Sort(mounts)
	if !slices.Equal(mounts, want) {
		m.t.Errorf("the container has the volumes %q, want %q", mounts, want)
	}
}

func TestPodmanChangesKeepTheDataOfAnApp(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	counts := []string{"count", "/data"}
	admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "no data yet"}}))
	for i, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		name   string
		args   []string
		result string // of the change
	}{
		{"an image that keeps data", []string{"--image", registry.push("2", appImage{command: counts, volume: "/data"})}, ""},
		{"another variable", []string{"--variable", "A=1"}, ""},
		{"a version that declares nothing", []string{"--image", registry.push("3", appImage{command: counts})}, ""},
		{"a version that ends at once", []string{
			"--image", registry.push("4", appImage{command: []string{"fail", "no such file"}, volume: "/config"}), "--ready-timeout", "10s",
		}, "undone"},
	} {
		t.Run(step.name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			r := admin.change("change", "blog/web", append(step.args, "--json")...)
			if step.result == "" && r.exitCode != 0 {
				t.Fatalf("the change exited with %d: %s", r.exitCode, r.stderr)
			}
			if step.result != "" {
				checkFailure(t, r, step.result)
			}
			now := admin.appNow()
			if got, want := placed(now.Volumes), []string{"/data web-data"}; !slices.Equal(got, want) {
				t.Errorf("the app has the volumes %q, want %q", got, want)
			}
			if got, want := m.counted(now), strconv.Itoa(i+1); got != want {
				t.Errorf("the app started %s times with its data, want %s", got, want)
			}
			m.checkVolumes(now)
		})
	}

	left := admin.volumeNamed("blog/web-config")
	if left.ID == "" {
		t.Errorf("the change that went back left the volume %+v, want one with an ID", left)
	}
	if !slices.Contains(m.volumesOf(m.projects[0]), volumePrefix+left.ID) {
		t.Errorf("the change that went back left the volume %+v, and the machine has the volumes of %q, want them to have %q", left, m.volumesOf(m.projects[0]), volumePrefix+left.ID)
	}
	if r := admin.deleteVolume("blog/web-config", "--yes"); r.exitCode != 0 {
		t.Errorf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestPodmanAppGoesBackToItsDataAndUpdatesWithIt(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	counts := []string{"count", "/data"}
	admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: counts, volume: "/data"}))
	registry.push("1", appImage{command: counts}) // the tag has a newer version now
	for _, step := range []struct {               //nolint:paralleltest // each step begins where the one before ended
		args   []string
		starts string // with the data that the app has after the step
	}{
		{[]string{"change", "blog/web", "--volume", "other:/data"}, "1"},
		{[]string{"go-back", "blog/web", "1"}, "2"},
		{[]string{"update-image", "blog/web"}, "3"},
	} {
		t.Run(step.args[0], func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			admin.changed(step.args[0], step.args[1], step.args[2:]...)
			now := admin.appNow()
			if got := m.counted(now); got != step.starts {
				t.Errorf("the app started %s times with its data, want %s", got, step.starts)
			}
			m.checkVolumes(now)
		})
	}
}

func TestPodmanApplyingAgainKeepsTheDataOfAnApp(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}, volume: "/data"})
	created := admin.createdApp("blog/web", "--image", image, "--volume", "files:/files")
	unit := m.unitOf(created.ID)

	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if got := m.counted(now); got != "2" {
		t.Errorf("the app started %s times, want 2", got)
	}
	m.checkVolumes(now)
	m.checkDrift(admin)
	if got := m.unitOf(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
}

func TestPodmanVolumeIsSharedOnlyInItsProject(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}})
	for _, test := range []struct{ name, starts string }{ //nolint:paralleltest // each step begins where the one before ended
		{"blog/web", "1"},
		{"blog/worker", "2"}, // it finds what the other one wrote
		{"shop/web", "1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			created := admin.createdApp(test.name, "--image", image, "--volume", "data:/data")
			if got := m.counted(created); got != test.starts {
				t.Errorf("the app finds that it started %s times, want %s", got, test.starts)
			}
		})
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
	// Without the label, nobody could tell of which project it is, and the other tests on the
	// machine could create no app meanwhile.
	m.run("podman", "volume", "create", "--label", "nori.project=another", taken)
	t.Cleanup(func() {
		if _, err := m.try("podman", "volume", "rm", taken); err != nil {
			t.Errorf("the volume of someone else is gone: %v", err)
		}
	})

	release()
	waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	ended := admin.operation(started.ID)
	if ended.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", ended.Result, ended.Reason)
	}
	if want := "the volume " + taken + ", which Nori did not create"; !strings.Contains(ended.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", ended.Reason, want)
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
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"count", "/data"}})
	created := admin.createdApp("blog/db", "--image", image, "--volume", "data:/data")
	name := volumePrefix + created.Volumes[0].ID
	folder := strings.TrimSpace(m.run("podman", "volume", "inspect", "--format", "{{.Mountpoint}}", name))

	admin.changed("remove", "blog/db")
	again := admin.createdApp("blog/again", "--image", image, "--volume", "data:/data")
	if got := m.counted(again); got != "2" {
		t.Errorf("after the first app was removed, another one with its volume started %s times, want 2", got)
	}
	admin.changed("remove", "blog/again")

	m.run("podman", "create", "--name", m.name, "--volume", name+":/data", m.createImage(), "sleep", "infinity")
	r := admin.deleteVolume("blog/data", "--yes")
	if r.exitCode != exitNotDone {
		t.Errorf("while another container has the volume, volume delete exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := "is being used by the following container"; !strings.Contains(r.stderr, want) {
		t.Errorf("while another container has the volume, volume delete printed %q, want it to say %q", r.stderr, want)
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

// An app that is between two attempts, or stopped, has no container, and Podman would
// delete its data. After a change that was abandoned, only its unit says that it has the
// volume.
func TestPodmanVolumeInTheUnitOfAnAppIsNotDeleted(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	counts := registry.push("1", appImage{command: []string{"count", "/data"}})
	created := admin.createdApp("blog/db", "--image", counts, "--volume", "data:/data")
	name := volumePrefix + created.Volumes[0].ID
	folder := strings.TrimSpace(m.run("podman", "volume", "inspect", "--format", "{{.Mountpoint}}", name))
	admin.changed("remove", "blog/db")
	web := admin.createdApp("blog/web", "--image", registry.push("2", appImage{command: []string{"serve", "hello"}}))

	started := readJSON[appOperation](admin, "app", "change", "blog/web", "--image", counts, "--volume", "data:/data", "--no-wait")
	admin.waitLongerForStep(started.ID, "checking") // the new container runs already
	m.losesOperation(admin, agent, started.ID)
	if o := admin.operation(started.ID); o.Result != "abandoned" {
		t.Fatalf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
	}
	m.run("systemctl", "--user", "stop", appPrefix+web.ID)
	if users := m.run("podman", "ps", "--all", "--filter", "volume="+name, "--format", "{{.Names}}"); users != "" {
		t.Fatalf("the containers %q have the volume, so Podman refuses to delete it by itself", users)
	}

	checkFailure(t, admin.deleteVolume("blog/data", "--yes", "--json"), "failed", "the app blog/web still has the volume on the machine")
	if _, err := os.Stat(folder); err != nil {
		t.Errorf("the data is gone: %v", err)
	}
	m.run("systemctl", "--user", "start", appPrefix+web.ID)
	waitUntil(t, "the app has what db and its first start kept", func() bool { return m.counted(web) == "3" })

	admin.changed("apply", "blog/web") // it has the volumes that the server knows again
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("after app apply, volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the machine still has %s: %v", folder, err)
	}
}

// losesOperation kills the agent of the machine, and lets in one without the record of an
// operation, as after a backup is restored.
func (m *podmanMachine) losesOperation(admin *computer, agent *process, id string) {
	m.t.Helper()
	kill(agent.cmd)
	<-agent.exited
	record := filepath.Join(m.data, "operations", id)
	if _, err := os.Stat(record); err != nil {
		m.t.Fatal(err)
	}
	if err := os.RemoveAll(record); err != nil {
		m.t.Fatal(err)
	}
	refused := start(m.t, m.command(context.Background(), "agent", "--data", m.data))
	refused.waitForMessage(saysMissingOperation)
	if r := admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		m.t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	refused.stop()
	m.startAgent("agent", "--data", m.data)
	admin.waitForMachine("web", true)
}
