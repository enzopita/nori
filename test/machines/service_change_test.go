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
		if now.State != "healthy" || now.Image == before.Image {
			t.Errorf("the app is %+v, want it healthy with another image than %s", now, before.Image)
		}
		if got := m.variable(t, now, "CHANGED"); got != "1" {
			t.Errorf("the app received %q, want 1", got)
		}
		m.checkLogOfWeb(t, log)
	})
	step(t, "or go back", func(t *testing.T, m *machine) {
		before := m.app(t, "web")
		r := m.run(t, m.change("web", "--image "+endsAtOnce+" -e CHANGED=2 --ready-timeout 15s --json"))
		if r.exitCode != notDone || !strings.Contains(r.stderr, `"undone"`) {
			t.Errorf("a change that does not work exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
		}
		if now := m.app(t, "web"); !reflect.DeepEqual(now, before) {
			t.Errorf("the app is %+v, want %+v", now, before)
		}
		if got := m.variable(t, before, "CHANGED"); got != "1" {
			t.Errorf("the app received %q, want 1 again", got)
		}
	})
}

// The server is away the whole time, so that the app comes back only if the agent does
// not wait for it.
func TestAgentFinishesAChangeAfterItsMachineRestarted(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")
	home.must(t, other.create("web", webImage))

	for _, test := range []struct {
		name    string
		options string
		restart func(*machine, *testing.T)
		result  string
	}{
		{"and goes back", "--image " + endsAtOnce + " --ready-timeout 30s", (*machine).restart, "undone"},
		{"and goes back after a loss of power", "--image " + endsAtOnce + " --ready-timeout 30s", (*machine).losePower, "undone"},
		// The time that the app has includes the one that the machine is off.
		{"and stays", "--image " + otherWebImage + " --ready-timeout 10m", (*machine).restart, "succeeded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := other.app(t, "web")
			started := answerOf[listedOperation](t, home, strings.TrimPrefix(other.change("web", test.options), "nori ")+" --no-wait")
			waitUntil(t, "the new container is there", func() bool {
				steps := answerOf[listedOperation](t, home, "operation show "+started.ID).Steps
				return len(steps) > 0 && steps[len(steps)-1].Step == "checking"
			})
			home.must(t, userSystemctl+"stop nori-server")
			test.restart(other, t)

			waitUntil(t, "the agent ends the operation", func() bool {
				return strings.Contains(other.run(t, "sudo cat "+agentData+"/operations/"+started.ID+"/record.json").stdout, `"outcome"`)
			})
			if state := other.property(t, "nori-app-"+before.ID, "ActiveState"); state != "active" {
				t.Errorf("without the server, the app is %s, want active", state)
			}
			image := strings.TrimSpace(other.must(t, "sudo -iu nori podman container inspect --format {{.ImageName}} nori-app-"+before.ID))
			if went := image == before.Image; went != (test.result == "undone") {
				t.Errorf("without the server, the app has the image %s, and it had %s. The change is %s", image, before.Image, test.result)
			}

			home.must(t, userSystemctl+"start nori-server")
			i.waitForMachine(t, other, true)
			waitUntil(t, "the operation ends", func() bool { return answerOf[listedOperation](t, home, "operation show "+started.ID).EndedAt != "" })
			if ended := answerOf[listedOperation](t, home, "operation show "+started.ID); ended.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", ended.Result, ended.Reason, test.result)
			}
			if now := other.app(t, "web"); now.State != "running" || now.Image != image {
				t.Errorf("the app is %+v, want it to run with %s", now, image)
			}
		})
	}
}
