package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// edits replaces a text in a file of the machine.
func (m *podmanMachine) edits(path, from, to string) {
	m.t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		m.t.Fatal(err)
	}
	if !strings.Contains(string(content), from) {
		m.t.Fatalf("%s has no %q:\n%s", path, from, content)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(content), from, to, 1)), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

// quadletOf returns the path of the unit of an app.
func (m *podmanMachine) quadletOf(of app) string {
	return filepath.Join(m.units(), appPrefix+of.ID+".container")
}

// checkDrift checks the kinds of drift that blog/web has, and that the list says it too.
func (m *podmanMachine) checkDrift(admin *computer, want ...string) []drift {
	m.t.Helper()
	drift := admin.appNow().Drift
	if got := kindsOf(drift); !slices.Equal(got, want) {
		m.t.Errorf("the app has the drift %+v, want %v", drift, want)
	}
	if listed := strings.Contains(admin.nori("", "app", "list").stdout, "with drift"); listed != (len(want) > 0) {
		m.t.Errorf("that app list shows drift is %t, want %t", listed, len(want) > 0)
	}
	return drift
}

// repairs applies blog/web again, and checks that it is as Nori recorded it.
func (m *podmanMachine) repairs(admin *computer, created app) {
	m.t.Helper()
	before := m.container(created)
	admin.changed("apply", "blog/web")
	m.checkDrift(admin)
	if now := m.container(created); now == "" || now == before {
		m.t.Errorf("the container is %q, want another one than %q", now, before)
	}
	if got := m.answer(created); got != "hello" {
		m.t.Errorf("the app answers %q, want hello", got)
	}
}

// endsContainer ends the container of an app with a command of Podman. systemd cleans the
// container at the same moment, and Podman can then report that it cannot do it too, so
// what counts is that the container is gone.
func (m *podmanMachine) endsContainer(of app, command ...string) {
	m.t.Helper()
	id, _, _ := strings.Cut(m.container(of), " ")
	if _, err := m.try("podman", append(command, "--time", "0", appPrefix+of.ID)...); err != nil {
		m.t.Log(err)
	}
	waitAtMost(m.t, 30*time.Second, "the container of the app is gone", func() bool { return !strings.HasPrefix(m.container(of), id) })
}

func TestPodmanDriftOfAnAppIsShownAndUndone(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	web := admin.createdApp("blog/web", "--image", image, "--variable", "LEVEL=info", "--variable", "SECRET=a"+notInUnits,
		"--", "serve", "hello", "primary", "replica")
	service, unit := appPrefix+web.ID, m.unitOf(web.ID)
	m.checkDrift(admin)

	t.Log("systemd and Podman start other containers of the app by themselves")
	m.run("systemctl", "--user", "restart", service)
	m.checkDrift(admin)
	m.endsContainer(web, "stop")
	waitAtMost(t, 30*time.Second, "systemd starts the app again", func() bool {
		return m.container(web) != "" && admin.appNow().State == "running"
	})
	m.checkDrift(admin)

	t.Log("someone changes the unit")
	m.edits(m.quadletOf(web), "LEVEL=info", "LEVEL=hunter2")
	m.run("systemctl", "--user", "daemon-reload")
	drift := m.checkDrift(admin, "unit-changed")
	if want := []string{"Environment LEVEL"}; !slices.Equal(drift[0].Options, want) {
		t.Errorf("the drift names %v, want %v", drift[0].Options, want)
	}
	if r := admin.change("restart", "blog/web"); r.exitCode != exitConflict || strings.Contains(r.stderr, "hunter2") {
		t.Errorf("app restart exited with %d and printed %q, want %d and no value", r.exitCode, r.stderr, exitConflict)
	}

	t.Log("the container starts from that unit, which someone then puts back")
	m.run("systemctl", "--user", "restart", service)
	m.edits(m.quadletOf(web), "LEVEL=hunter2", "LEVEL=info")
	m.run("systemctl", "--user", "daemon-reload")
	drift = m.checkDrift(admin, "container-changed")
	if want := "Environment LEVEL"; !slices.Contains(drift[0].Options, want) {
		t.Errorf("the drift names %v, want %s too", drift[0].Options, want)
	}
	m.repairs(admin, web)
	m.checkEnvironment(admin.appNow(), map[string]string{"LEVEL": "info", "SECRET": "a" + notInUnits})

	t.Log("the container starts with its arguments in another order, which someone then puts back")
	m.edits(m.quadletOf(web), `"primary" "replica"`, `"replica" "primary"`)
	m.run("systemctl", "--user", "daemon-reload")
	m.run("systemctl", "--user", "restart", service)
	m.edits(m.quadletOf(web), `"replica" "primary"`, `"primary" "replica"`)
	m.run("systemctl", "--user", "daemon-reload")
	drift = m.checkDrift(admin, "container-changed")
	if want := []string{"Cmd"}; !slices.Equal(drift[0].Options, want) {
		t.Errorf("the drift names %v, want %v", drift[0].Options, want)
	}
	m.repairs(admin, web)

	t.Log("someone updates the container")
	m.run("podman", "update", "--memory", "512m", service)
	m.checkDrift(admin, "container-changed")
	m.repairs(admin, web)

	t.Log("someone stops the app through systemd")
	m.run("systemctl", "--user", "stop", service)
	m.checkDrift(admin, "stopped")
	m.repairs(admin, web)

	t.Log("someone deletes the unit")
	if err := os.Remove(m.quadletOf(web)); err != nil {
		t.Fatal(err)
	}
	m.run("systemctl", "--user", "daemon-reload")
	m.checkDrift(admin, "unit-missing")
	m.repairs(admin, web)
	got := m.unitOf(web.ID)
	if withoutSecrets(got) != withoutSecrets(unit) {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
	if secrets := m.secretsOf(m.projects[0]); len(secrets) != 1 || !strings.Contains(got, "Secret="+secrets[0]+",") {
		t.Errorf("the machine has the secrets %v, want only the one that the unit uses:\n%s", secrets, got)
	}
}

func TestPodmanConfigFileThatSomeoneChangedIsDrift(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	web := admin.createdApp("blog/web", "--image", image, "--file", admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
	m.checkDrift(admin)
	m.run("systemctl", "--user", "restart", appPrefix+web.ID)
	m.checkDrift(admin)

	files, err := filepath.Glob(filepath.Join(m.filesOf(appPrefix+web.ID), "*", "1"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the machine has the files %q (%v), want one", files, err)
	}
	for kind, command := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"file-changed": {"sed", "--in-place", "s/1/2/"},
		"file-missing": {"rm", "--force"},
	} {
		t.Run(kind, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			m.run(command[0], append(command[1:], files...)...)
			drift := m.checkDrift(admin, kind)
			if want := []string{"/etc/x.conf"}; !slices.Equal(drift[0].Options, want) {
				t.Errorf("the drift names %v, want %v", drift[0].Options, want)
			}
			m.repairs(admin, web)
			if got := m.read(web, "/etc/x.conf"); got != "level=1" {
				t.Errorf("the app reads %q, want level=1", got)
			}
			if files, err = filepath.Glob(filepath.Join(m.filesOf(appPrefix+web.ID), "*", "1")); err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 {
				t.Fatalf("the machine has the files %q, want one", files)
			}
		})
	}
}

// withoutSecrets returns a unit without the lines that name a secret of Podman, which
// has another name each time that the app is applied.
func withoutSecrets(unit string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(unit, "\n"), func(line string) bool { return strings.HasPrefix(line, "Secret=") }), "\n")
}

// Someone can change how systemd runs an app without its unit.
func TestPodmanFilesOfSomeoneElseForAnAppAreDrift(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	web := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	service := appPrefix + web.ID + ".service"
	config := filepath.Dir(filepath.Dir(m.units()))
	t.Cleanup(func() {
		for _, left := range []string{m.quadletOf(web) + ".d", filepath.Join(config, "systemd", "user", service), filepath.Join(config, "systemd", "user", service+".d")} {
			if err := os.RemoveAll(left); err != nil {
				t.Error(err)
			}
		}
		if _, err := m.try("systemctl", "--user", "revert", service); err != nil {
			t.Error(err)
		}
	})

	for _, step := range []struct {
		name    string
		changes func()
	}{
		{"systemctl set-property", func() { m.run("systemctl", "--user", "set-property", service, "MemoryMax=512M") }},
		{"systemctl set-property --runtime", func() { m.run("systemctl", "--user", "set-property", "--runtime", service, "MemoryMax=512M") }},
		{"systemctl mask", func() { m.run("systemctl", "--user", "mask", service) }},
		{"a folder of Quadlet", func() {
			if err := os.MkdirAll(m.quadletOf(web)+".d", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(m.quadletOf(web)+".d", "10-mine.conf"), []byte("[Container]\nEnvironment=MINE=1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			m.run("systemctl", "--user", "daemon-reload")
		}},
	} {
		t.Log(step.name)
		step.changes()
		m.checkDrift(admin, "unit-changed")
		m.repairs(admin, web)
	}

	m.run("systemctl", "--user", "set-property", service, "MemoryMax=512M")
	admin.changed("remove", "blog/web")
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
	if left := m.run("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", service); left != "" {
		t.Errorf("systemd still has %s", left)
	}
}

func TestPodmanStoppedAppStaysStoppedOnceItIsAppliedAgain(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	web := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	admin.changed("stop", "blog/web")
	m.checkDrift(admin)

	m.run("systemctl", "--user", "start", appPrefix+web.ID)
	m.checkDrift(admin, "started")
	admin.changed("apply", "blog/web")
	m.checkDrift(admin)
	if now := m.container(web); now != "" {
		t.Errorf("the app that should be stopped has the container %q", now)
	}
	if by := m.property(web, "WantedBy"); by != "" {
		t.Errorf("systemd starts the app with %s, want nothing to start it", by)
	}
}

func TestPodmanAppThatWasTakenApartIsRemoved(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	first, second := admin.createdApp("blog/first", "--image", image), admin.createdApp("blog/second", "--image", image)

	// systemd wants to start the first one again, and knows nothing of the second one.
	m.endsContainer(first, "rm", "--force")
	m.run("systemctl", "--user", "stop", appPrefix+second.ID)
	if err := os.Remove(m.quadletOf(second)); err != nil {
		t.Fatal(err)
	}
	m.run("systemctl", "--user", "daemon-reload")

	admin.changed("remove", "blog/first")
	admin.changed("remove", "blog/second")
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
	for _, removed := range []app{first, second} {
		if left := m.run("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", appPrefix+removed.ID+"*"); left != "" {
			t.Errorf("systemd still has %s", left)
		}
	}
}
