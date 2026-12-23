package test

import (
	"strconv"
	"strings"
	"testing"
)

// moment returns when something happened last to the service of an app, in microseconds,
// as a property of systemd has it.
func (m *podmanMachine) moment(of app, property string) int64 {
	m.t.Helper()
	at, err := strconv.ParseInt(m.property(of, property), 10, 64)
	if err != nil {
		m.t.Fatal(err)
	}
	return at
}

// startTogether makes systemd start apps as when the machine starts: because one unit wants
// all of them. It returns once each one started or failed. Asking systemctl for several
// units is something else: systemd can start the first one before it hears of the next.
func (m *podmanMachine) startTogether(apps ...app) {
	m.t.Helper()
	var services []string
	for i := range apps {
		services = append(services, appPrefix+apps[i].ID+".service")
	}
	all := strings.Join(services, " ")
	m.run("systemd-run", "--user", "--quiet", "--collect", "--wait", "--unit="+m.name+"-start", "--property=Wants="+all, "--property=After="+all, "true")
}

func TestPodmanAppStartsOnceTheOneThatItNeedsIsHealthy(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	plain := registry.push("plain", appImage{command: []string{"serve", "hello"}})
	db := admin.createdApp("blog/db", "--image", registry.push("db", appImage{
		command: []string{"serve", "hello"}, healthCheck: []string{"CMD", "/" + appProgram, "check"}, ofDocker: true,
	}))
	m.run("podman", "exec", appPrefix+db.ID, "/"+appProgram, "break")

	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", plain, "--depends-on", "db=healthy", "--no-wait")
	admin.waitForStep(started.ID, "waiting")
	if units := m.unitsOf(m.projects[0]); len(units) != 1 {
		t.Errorf("the machine has the units %v before the database is healthy, want only the one of the database", units)
	}
	m.run("podman", "exec", appPrefix+db.ID, "/"+appProgram, "mend")
	if r := admin.operate("operation", "watch", started.ID); r.exitCode != 0 {
		t.Fatalf("the operation exited with %d: %s", r.exitCode, r.stderr)
	}
	web := admin.appNow()
	container := m.container(web)

	// What happens to the database later leaves the app alone, and nothing starts it again.
	admin.changed("restart", "blog/db")
	if now := m.container(web); now != container {
		t.Errorf("after the database was restarted, the app has the container %q, want still %q", now, container)
	}
	admin.changed("stop", "blog/db")
	checkFailure(t, admin.change("restart", "blog/web", "--json"), "failed",
		"it depends on blog/db, which does not run, and nothing starts it. To start it: nori app start blog/db")
	if now := m.container(web); now != container {
		t.Errorf("after the restart that failed, the app has the container %q, want still %q", now, container)
	}
	if state := m.property(db, "ActiveState"); state != "inactive" {
		t.Errorf("the database that someone stopped is %s", state)
	}

	// The image of web has no health check, which the server knows from the machine.
	refused := parseFailure(t, admin.createApp("blog/api", "--image", plain, "--depends-on", "web=healthy", "--json").stderr)
	if want := "invalid-request"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "the app has no health check"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
}

// systemd starts the apps like this when the machine starts, without Nori.
func TestPodmanSystemdKeepsTheOrderOfTheApps(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	serve := registry.push("serve", appImage{command: []string{"serve", "hello"}})
	need := registry.push("need", appImage{command: []string{"need", "http://db:8080"}}) // which ends if it does not reach blog/db
	admin.createdApp("blog/db", "--image", serve)
	web := admin.createdApp("blog/web", "--image", need)
	api := admin.createdApp("blog/api", "--image", serve, "--depends-on", "web")
	systemctl := func(action string, of ...app) {
		t.Helper()
		for i := range of {
			m.run("systemctl", "--user", action, appPrefix+of[i].ID)
		}
	}

	systemctl("stop", api, web)
	m.startTogether(api, web)
	for name, of := range map[string]app{"blog/web": web, "blog/api": api} {
		if state := m.property(of, "ActiveState"); state != "active" {
			t.Fatalf("the app %s is %s, want systemd to have started it again", name, state)
		}
	}
	if ready, began := m.moment(web, "ActiveEnterTimestampMonotonic"), m.moment(api, "InactiveExitTimestampMonotonic"); began < ready {
		t.Errorf("the app began at %d µs, before the one that it depends on ran at %d µs", began, ready)
	}

	systemctl("stop", api, web)
	systemctl("start", api)
	if state := m.property(web, "ActiveState"); state != "inactive" {
		t.Errorf("the app that nobody started is %s, because another one depends on it", state)
	}

	systemctl("stop", api)
	admin.changed("stop", "blog/db")
	m.startTogether(api, web) // of which web ends at once
	if state := m.property(api, "ActiveState"); state != "active" {
		t.Errorf("the app is %s while the one that it depends on keeps failing, want active", state)
	}
}
