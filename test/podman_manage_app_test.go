package test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// property returns what systemd says of the service of an app.
func (m *podmanMachine) property(of app, name string) string {
	m.t.Helper()
	return strings.TrimSpace(m.run("systemctl", "--user", "show", "--property="+name, "--value", appPrefix+of.ID))
}

// waits returns how long systemd waited each time before it started an app again,
// from when the app says that it starts and that it ends.
func (m *podmanMachine) waits(of app) []time.Duration {
	m.t.Helper()
	var found []time.Duration
	ended := 0.0
	for line := range strings.Lines(m.run("journalctl", "--user", "--unit", appPrefix+of.ID, "--output", "short-unix", "--no-pager")) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		at, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue // the journal says something of itself
		}
		switch fields[len(fields)-1] {
		case "ended":
			ended = at
		case "started":
			if ended != 0 {
				found = append(found, time.Duration((at-ended)*float64(time.Second)))
			}
			ended = 0
		}
	}
	return found
}

// createNeedy creates the app blog/db, and blog/web, which ends when it does not reach
// the other one.
func (m *podmanMachine) createNeedy(admin *computer) (web app) {
	m.t.Helper()
	registry := m.startRegistry()
	admin.createdApp("blog/db", "--image", registry.push("db", appImage{command: []string{"serve", "hello"}}))
	return admin.createdApp("blog/web", "--image", registry.push("web", appImage{command: []string{"need", "http://db:8080"}}))
}

func TestPodmanAppIsStartedAgainUntilWhatItNeedsIsBack(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	web := m.createNeedy(admin)

	admin.changed("stop", "blog/db")
	var waits []time.Duration
	waitAtMost(t, time.Minute, "the app is started again 4 times", func() bool {
		waits = m.waits(web)
		return len(waits) >= 4
	})
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		// Starting a container takes a while, and systemd rounds the waits down a little.
		if waits[i] < want*9/10 {
			t.Errorf("systemd waited %s before the start %d, want at least %s", waits[i], i+2, want*9/10)
		}
		if waits[i] > want+4*time.Second {
			t.Errorf("systemd waited %s before the start %d, want at most %s", waits[i], i+2, want+4*time.Second)
		}
	}
	failing := admin.appNow()
	if failing.State != "restarting" {
		t.Errorf("the app is %s, want restarting", failing.State)
	}
	if failing.Failures < 4 {
		t.Errorf("the app failed %d times, want at least 4", failing.Failures)
	}

	// An attempt that someone asks systemd for counts like the others, so this gets in
	// seconds to where the app is after 10 minutes.
	waitAtMost(t, time.Minute, "the wait is the longest one", func() bool {
		if m.property(web, "SubState") == "auto-restart" {
			m.try("systemctl", "--user", "start", appPrefix+web.ID) //nolint:errcheck // the app can end before systemd answers
		}
		return m.property(web, "RestartUSecNext") == "1min"
	})
	before := admin.appNow().Failures
	admin.changed("start", "blog/db")
	waitAtMost(t, 90*time.Second, "the app runs again by itself", func() bool { return admin.appNow().State == "running" })
	if now := admin.appNow(); now.Failures < before {
		t.Errorf("the app failed %d times, and %d right after it runs again", before, now.Failures)
	}
}

// shortStableTime is a nori that is released but for one thing: it forgets the
// failures of an app after 20 seconds, instead of 10 minutes.
func shortStableTime(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../dist/nori-short-linux-" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("mise run test:podman builds this: %v", err)
	}
	return path
}

func TestPodmanFailuresAreForgottenWithoutTouchingTheContainer(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	m.binary = shortStableTime(t)
	_, admin, _ := m.joinWithProjects("blog")
	web := m.createNeedy(admin)
	admin.changed("stop", "blog/db")
	waitAtMost(t, time.Minute, "the app fails 3 times", func() bool { return admin.appNow().Failures >= 3 })
	admin.changed("start", "blog/db")
	waitAtMost(t, time.Minute, "the app runs again", func() bool { return admin.appNow().State == "running" })
	if now := admin.appNow().Failures; now < 3 {
		t.Errorf("the app failed %d times right after it runs again, want at least 3", now)
	}
	running := m.container(web)

	waitAtMost(t, time.Minute, "the failures are forgotten", func() bool { return admin.appNow().Failures == 0 })
	if now := m.container(web); now != running {
		t.Errorf("the container was %q, and is %q after the failures were forgotten", running, now)
	}
	m.run("podman", "kill", appPrefix+web.ID)
	began := time.Now()
	waitAtMost(t, 30*time.Second, "the app has another container", func() bool {
		now := m.container(web)
		return now != "" && now != running
	})
	if took := time.Since(began); took > 5*time.Second { // it would wait for 8 seconds or more
		t.Errorf("systemd took %s to start the app again, want about 1 s", took)
	}
	if now := admin.appNow(); now.Failures != 1 {
		t.Errorf("the app failed %d times since the others were forgotten, want once", now.Failures)
	}
}

func TestPodmanStoppingAnAppEndsTheAttempts(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"end", "3", "11s"}}))
	waitAtMost(t, 30*time.Second, "the app ends by itself", func() bool { return admin.appNow().State == "restarting" })

	admin.changed("stop", "blog/web")
	now := admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	if now.Failures != 0 {
		t.Errorf("the app failed %d times, want 0", now.Failures)
	}
	time.Sleep(4 * time.Second) // more than the wait that the app had
	if now := m.container(created); now != "" {
		t.Errorf("the app that was stopped has the container %q", now)
	}
	if now := admin.appNow().State; now != "stopped" {
		t.Errorf("the app is %s later, want stopped", now)
	}
}

func TestPodmanAppIsStoppedStartedAndRestarted(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
	first := m.container(created)

	admin.changed("start", "blog/web")
	if now := m.container(created); now != first {
		t.Errorf("starting the app that was running changed its container from %q to %q", first, now)
	}
	admin.changed("stop", "blog/web")
	if now := m.container(created); now != "" {
		t.Errorf("the app that was stopped has the container %q", now)
	}
	if now := admin.appNow().State; now != "stopped" {
		t.Errorf("the app is %s, want stopped", now)
	}
	if by := m.property(created, "WantedBy"); by != "" {
		t.Errorf("systemd starts the app that was stopped with %s", by)
	}

	before := first
	for _, action := range []string{"start", "restart"} {
		start := time.Now()
		admin.changed(action, "blog/web")
		if took := time.Since(start); took < 10*time.Second {
			t.Errorf("app %s ended after %s, before the app was ready", action, took)
		}
		now := m.container(created)
		if now == "" {
			t.Errorf("after app %s, the app has no container", action)
		}
		if now == before {
			t.Errorf("after app %s, the container is %q, want another one than %q", action, now, before)
		}
		before = now
		if got, err := m.fetch(created, "http://web:8080"); err != nil {
			t.Fatalf("after app %s, the app does not answer: %v", action, err)
		} else if got != "hello" {
			t.Errorf("after app %s, the app answers %q, want hello", action, got)
		}
		if by, want := m.property(created, "WantedBy"), "default.target"; by != want {
			t.Errorf("after app %s, systemd starts the app with %q, want %s", action, by, want)
		}
	}
}

func TestPodmanRemovedAppLeavesNothing(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	web, api := admin.createdApp("blog/web", "--image", image), admin.createdApp("blog/api", "--image", image)

	admin.changed("remove", "blog/web")
	there := m.traces(m.projects[0])
	if strings.Contains(there, web.ID) {
		t.Errorf("the machine still has something of the app %s:\n%s", web.ID, there)
	}
	if !strings.Contains(there, api.ID) {
		t.Errorf("the machine has nothing of the other app, %s:\n%s", api.ID, there)
	}
	if want := "network "; !strings.Contains(there, want) {
		t.Errorf("the machine has:\n%s\nwant it to have %q", there, want)
	}
	if got, err := m.fetch(api, "http://api:8080"); err != nil {
		t.Fatalf("the other app does not answer: %v", err)
	} else if got != "hello" {
		t.Errorf("the other app answers %q, want hello", got)
	}
	second := admin.createdApp("blog/web", "--image", image)
	if second.ID == web.ID {
		t.Errorf("the new app has the ID %s, want another one than %s", second.ID, web.ID)
	}
	if second.Revision == nil {
		t.Fatal("the new app has no revision")
	}
	if second.Revision.Number != 1 {
		t.Errorf("the new app has the revision %d, want 1", second.Revision.Number)
	}

	for _, name := range []string{"blog/web", "blog/api"} {
		admin.changed("remove", name)
	}
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has:\n%s", left)
	}
	if left := m.servicesOf(web, api, second); left != "" {
		t.Errorf("systemd still has %s", left)
	}
}

// Someone can give a container the name of the one of an app that is stopped, copy
// its labels, or connect a container to the network of a project.
func TestPodmanContainersOfOthersStay(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "hello"}}))
	admin.changed("change", "blog/web", "--variable", "SECOND=1") // to go back from
	registry.push("1", appImage{command: []string{"serve", "newer"}})
	admin.changed("stop", "blog/web")
	named, copied, other := appPrefix+created.ID, m.name, m.createImage()
	t.Cleanup(func() {
		if _, err := m.try("podman", "rm", "--force", "--ignore", "--time", "0", named); err != nil {
			t.Error(err)
		}
	})
	m.run("podman", "run", "--detach", "--name", named, other, "sleep", "infinity")
	m.run("podman", "run", "--detach", "--name", copied, "--label", "nori.app="+created.ID, "--network", "nori-project-"+m.projects[0], other, "sleep", "infinity")
	running := func() []string {
		return []string{m.container(created), m.run("podman", "container", "inspect", "--format", "{{.Id}} {{.State.Pid}}", copied)}
	}
	before := running()

	for _, action := range []string{"start", "restart", "change", "go-back", "update-image", "apply"} { //nolint:paralleltest // the cases share a server
		t.Run(action, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.change(action, "blog/web", argumentsOf[action]...)
			if r.exitCode != exitNotDone {
				t.Errorf("exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if !strings.Contains(r.stderr, "the container "+named) {
				t.Errorf("printed %q, want the name of the container", r.stderr)
			}
		})
	}
	admin.changed("stop", "blog/web")
	if now := running(); !slices.Equal(now, before) {
		t.Errorf("before the app is removed, the containers of someone else were %q, and are %q", before, now)
	}
	admin.changed("remove", "blog/web")
	if now := running(); !slices.Equal(now, before) {
		t.Errorf("the containers of someone else were %q, and are %q", before, now)
	}
	if units := m.unitsOf(m.projects[0]); len(units) != 0 {
		t.Errorf("the machine still has the units %v", units)
	}
}
