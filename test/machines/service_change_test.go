package main

import (
	"reflect"
	"strings"
	"testing"
)

// otherWebImage is another version of webImage, and asksWeb is a health check for both.
const (
	otherWebImage = "nginx:1.28-alpine"
	asksWeb       = ` --health-cmd 'wget -q -O /dev/null http://127.0.0.1/'`
)

// change returns the command that changes an app of the project blog on a machine.
func (m *machine) change(name, options string) string {
	return "nori app change blog/" + m.system + "-" + name + " " + options
}

// variable returns a variable that the container of an app has.
func (m *machine) variable(t *testing.T, app listedApp, name string) string {
	t.Helper()
	return strings.TrimSpace(m.must(t, "sudo -iu nori podman exec nori-app-"+app.ID+" printenv "+name))
}

// Every system changes an app with a systemd and a Podman of its own.
func TestAppsAreChangedOnEverySystem(t *testing.T) {
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, machines[0], machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	machines[0].must(t, "nori project create blog")

	step(t, "and work", func(t *testing.T, m *machine) {
		m.must(t, m.create("web", webImage)+asksWeb+" -e CHANGED=0")
		before := m.app(t, "web")
		if before.State != "healthy" {
			t.Errorf("the app is %s, want healthy", before.State)
		}
		log := m.logOfWeb(t)
		m.must(t, m.change("web", "--image "+otherWebImage+" -e CHANGED=1"))
		now := m.app(t, "web")
		if now.State != "healthy" {
			t.Errorf("the app is %s, want healthy", now.State)
		}
		if now.Image == before.Image {
			t.Errorf("the app has the image %s, want another one than %s", now.Image, before.Image)
		}
		if got := m.variable(t, now, "CHANGED"); got != "1" {
			t.Errorf("the app received %q, want 1", got)
		}
		m.checkLogOfWeb(t, log)
	})
	step(t, "or go back", func(t *testing.T, m *machine) {
		before := m.app(t, "web")
		r := m.run(t, m.change("web", "--image "+endsAtOnce+" -e CHANGED=2 --ready-timeout 15s --json"))
		if r.exitCode != notDone {
			t.Errorf("a change that does not work exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
		}
		if want := `"undone"`; !strings.Contains(r.stderr, want) {
			t.Errorf("a change that does not work printed %q, want it to say %q", r.stderr, want)
		}
		if now := m.app(t, "web"); !reflect.DeepEqual(now, before) {
			t.Errorf("the app is %+v, want %+v", now, before)
		}
		if got := m.variable(t, before, "CHANGED"); got != "1" {
			t.Errorf("the app received %q, want 1 again", got)
		}
	})
}
