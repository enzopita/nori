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
	now := m.container(created)
	if now == "" {
		m.t.Error("the app has no container")
	}
	if now == before {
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

func TestPodmanDriftOfAnAppIsShownAndUndone(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	web := admin.createdApp("blog/web", "--image", image, "--variable", "LEVEL=info", "--variable", "SECRET=a"+notInUnits,
		"--", "serve", "hello", "primary", "replica")
	service, unit := appPrefix+web.ID, m.unitOf(web.ID)
	m.checkDrift(admin)

	t.Run("systemd and Podman start other containers of the app by themselves", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.run("systemctl", "--user", "restart", service)
		m.checkDrift(admin)
		m.endsContainer(web, "stop")
		waitAtMost(t, 30*time.Second, "systemd starts the app again", func() bool {
			return m.container(web) != "" && admin.appNow().State == "running"
		})
		m.checkDrift(admin)
	})
	t.Run("someone changes the unit", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.edits(m.quadletOf(web), "LEVEL=info", "LEVEL=hunter2")
		m.run("systemctl", "--user", "daemon-reload")
		drift := m.checkDrift(admin, "unit-changed")
		if want := []string{"Environment LEVEL"}; !slices.Equal(drift[0].Options, want) {
			t.Errorf("the drift names %v, want %v", drift[0].Options, want)
		}
		r := admin.change("restart", "blog/web")
		if r.exitCode != exitConflict {
			t.Errorf("app restart exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
		}
		if want := "hunter2"; strings.Contains(r.stderr, want) {
			t.Errorf("app restart printed %q, want it not to say %q", r.stderr, want)
		}
	})
	t.Run("the container starts from that unit, which someone then puts back", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.run("systemctl", "--user", "restart", service)
		m.edits(m.quadletOf(web), "LEVEL=hunter2", "LEVEL=info")
		m.run("systemctl", "--user", "daemon-reload")
		drift := m.checkDrift(admin, "container-changed")
		if want := "Environment LEVEL"; !slices.Contains(drift[0].Options, want) {
			t.Errorf("the drift names %v, want %s too", drift[0].Options, want)
		}
		m.repairs(admin, web)
		m.checkEnvironment(admin.appNow(), map[string]string{"LEVEL": "info", "SECRET": "a" + notInUnits})
	})
	t.Run("the container starts with its arguments in another order, which someone then puts back", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.edits(m.quadletOf(web), `"primary" "replica"`, `"replica" "primary"`)
		m.run("systemctl", "--user", "daemon-reload")
		m.run("systemctl", "--user", "restart", service)
		m.edits(m.quadletOf(web), `"replica" "primary"`, `"primary" "replica"`)
		m.run("systemctl", "--user", "daemon-reload")
		drift := m.checkDrift(admin, "container-changed")
		if want := []string{"Cmd"}; !slices.Equal(drift[0].Options, want) {
			t.Errorf("the drift names %v, want %v", drift[0].Options, want)
		}
		m.repairs(admin, web)
	})
	t.Run("someone updates the container", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.run("podman", "update", "--memory", "512m", service)
		m.checkDrift(admin, "container-changed")
		m.repairs(admin, web)
	})
	t.Run("someone stops the app through systemd", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
		m.run("systemctl", "--user", "stop", service)
		m.checkDrift(admin, "stopped")
		m.repairs(admin, web)
	})
	t.Run("someone deletes the unit", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		admin := admin.in(t)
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
		if secrets := m.secretsOf(m.projects[0]); len(secrets) != 1 {
			t.Fatalf("the machine has the secrets %v, want one", secrets)
		} else if !strings.Contains(got, "Secret="+secrets[0]+",") {
			t.Errorf("the machine has the secret %s, want the one that the unit uses:\n%s", secrets[0], got)
		}
	})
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
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("the machine has the files %q, want one", files)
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
func TestPodmanFilesOfSomeoneElseForAnAppAreDrift(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	web := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	service := appPrefix + web.ID + ".service"
	m.changedServices = []string{appPrefix + web.ID}

	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		name    string
		changes func(*testing.T, *podmanMachine)
	}{
		{"systemctl set-property", func(_ *testing.T, m *podmanMachine) {
			m.run("systemctl", "--user", "set-property", service, "MemoryMax=512M")
		}},
		{"systemctl set-property --runtime", func(_ *testing.T, m *podmanMachine) {
			m.run("systemctl", "--user", "set-property", "--runtime", service, "MemoryMax=512M")
		}},
		{"systemctl mask", func(_ *testing.T, m *podmanMachine) { m.run("systemctl", "--user", "mask", service) }},
		{"a folder of Quadlet", func(t *testing.T, m *podmanMachine) {
			t.Helper()
			if err := os.MkdirAll(m.quadletOf(web)+".d", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(m.quadletOf(web)+".d", "10-mine.conf"), []byte("[Container]\nEnvironment=MINE=1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			m.run("systemctl", "--user", "daemon-reload")
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			step.changes(t, m)
			m.checkDrift(admin, "unit-changed")
			m.repairs(admin, web)
		})
	}

	m.run("systemctl", "--user", "set-property", service, "MemoryMax=512M")
	admin.changed("remove", "blog/web")
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
	if left := m.servicesOf(web); left != "" {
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
	if left := m.servicesOf(first, second); left != "" {
		t.Errorf("systemd still has %s", left)
	}
}
