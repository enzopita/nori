package main

import (
	"slices"
	"strings"
	"testing"
)

// drift returns the kinds of what is not as Nori recorded it in an app of a machine.
func (m *machine) drift(t *testing.T, name string) []string {
	t.Helper()
	shown := answerOf[struct {
		Drift []struct {
			Kind string `json:"kind"`
		} `json:"drift"`
	}](t, m, "app show blog/"+m.system+"-"+name)
	kinds := make([]string, 0, len(shown.Drift))
	for _, d := range shown.Drift {
		kinds = append(kinds, d.Kind)
	}
	return kinds
}

// checkDrift checks the kinds of drift that an app of a machine has.
func (m *machine) checkDrift(t *testing.T, when, name string, want ...string) {
	t.Helper()
	if got := m.drift(t, name); !slices.Equal(got, want) {
		t.Errorf("%s, the app has the drift %v, want %v", when, got, want)
	}
}

// Every system has a Podman and a systemd of its own, which say how an app is.
func TestDriftIsShownAndUndoneOnEverySystem(t *testing.T) {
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
	step(t, "create an app", func(t *testing.T, m *machine) {
		m.must(t, "echo level=1 >drift.conf && "+m.create("web", webImage)+" -e LEVEL=info --file drift.conf:/etc/drift.conf")
		m.checkDrift(t, "once it is created", "web")
	})

	unitOf := func(app listedApp) string {
		return "/home/nori/.config/containers/systemd/nori-app-" + app.ID + ".container"
	}
	for _, test := range []struct {
		name    string
		command func(app listedApp) string
		want    string
	}{
		{"change the unit", func(app listedApp) string {
			return "sudo sed -i s/LEVEL=info/LEVEL=debug/ " + unitOf(app) + " && " + userSystemctl + "daemon-reload"
		}, "unit-changed"},
		{"delete the unit", func(app listedApp) string {
			return "sudo rm " + unitOf(app) + " && " + userSystemctl + "daemon-reload"
		}, "unit-missing"},
		{"change a config file", func(app listedApp) string {
			return "sudo sh -c 'sed -i s/1/2/ /home/nori/.local/share/nori-apps/" + app.ID + "/*/1'"
		}, "file-changed"},
		{"use systemctl set-property", func(app listedApp) string {
			return userSystemctl + "set-property nori-app-" + app.ID + ".service MemoryMax=512M"
		}, "unit-changed"},
		{"use podman update", func(app listedApp) string {
			return "sudo -iu nori podman update --memory 512m nori-app-" + app.ID
		}, "container-changed"},
		{"stop it through systemd", func(app listedApp) string { return userSystemctl + "stop nori-app-" + app.ID }, "stopped"},
	} {
		step(t, test.name, func(t *testing.T, m *machine) {
			m.must(t, test.command(m.app(t, "web")))
			m.checkDrift(t, "after that", "web", test.want)
			if r := m.run(t, "nori app restart blog/"+m.system+"-web"); r.exitCode != conflict {
				t.Errorf("app restart exited with %d, want %d: %s", r.exitCode, conflict, r.stderr)
			}
			m.must(t, "nori app apply blog/"+m.system+"-web")
			m.checkDrift(t, "once it is applied again", "web")
			if got := m.variable(t, m.app(t, "web"), "LEVEL"); got != "info" {
				t.Errorf("the app received %q, want info", got)
			}
			if got := strings.TrimSpace(m.must(t, "sudo -iu nori podman exec nori-app-"+m.app(t, "web").ID+" cat /etc/drift.conf")); got != "level=1" {
				t.Errorf("the app reads %q in its config file, want level=1", got)
			}
		})
	}
	step(t, "delete the container and remove the app", func(t *testing.T, m *machine) {
		app := m.app(t, "web")
		m.must(t, "sudo -iu nori podman rm --force --time 0 nori-app-"+app.ID)
		m.must(t, "nori app remove --yes blog/"+m.system+"-web")
		if left := m.must(t, userSystemctl+"list-units --all --plain --no-legend 'nori-app-*'"); left != "" {
			t.Errorf("systemd still has %s", left)
		}
		if left := m.must(t, "sudo find /home/nori/.config/containers/systemd /home/nori/.config/systemd /home/nori/.local/share/nori-apps -name '*"+app.ID+"*'"); left != "" {
			t.Errorf("the machine still has %s", left)
		}
	})
}

// A machine that starts again starts its apps by itself, which is not drift, and leaves
// what someone changed as it is.
func TestDriftStaysAfterTheMachineRestarts(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")
	for _, name := range []string{"same", "stopped", "changed", "started"} {
		home.must(t, other.create(name, webImage)+" -e LEVEL=info")
	}
	home.must(t, "nori app stop blog/"+other.system+"-stopped")
	home.must(t, "nori app stop blog/"+other.system+"-started")

	id := other.app(t, "changed").ID
	other.must(t, "sudo sed -i s/LEVEL=info/LEVEL=debug/ /home/nori/.config/containers/systemd/nori-app-"+id+".container && "+userSystemctl+"daemon-reload")
	other.must(t, userSystemctl+"start nori-app-"+other.app(t, "started").ID)
	other.checkDrift(t, "before the machine restarts", "changed", "unit-changed")
	other.checkDrift(t, "before the machine restarts", "started", "started")

	for name, restart := range map[string]func(*machine, *testing.T){"restarts": (*machine).restart, "loses power": (*machine).losePower} {
		t.Run("the machine "+name, func(t *testing.T) {
			restart(other, t)
			i.waitForMachine(t, other, true)
			// The server asks while the machine still starts its apps, so this looks more than once.
			waitUntil(t, "the app that nobody changed runs again", func() bool {
				other.checkDrift(t, "while the machine starts its apps", "same")
				return other.app(t, "same").State == "running"
			})
			other.checkDrift(t, "after the machine started", "same")
			other.checkDrift(t, "after the machine started", "stopped")
			if state := other.app(t, "stopped").State; state != "stopped" {
				t.Errorf("the app that someone stopped is %s", state)
			}
			if kinds := other.drift(t, "changed"); !slices.Contains(kinds, "unit-changed") {
				t.Errorf("the app has the drift %v, want its unit still changed", kinds)
			}
			if got := strings.TrimSpace(other.must(t, "sudo grep -c LEVEL=debug /home/nori/.config/containers/systemd/nori-app-"+id+".container")); got != "1" {
				t.Error("the unit does not have what someone wrote")
			}
		})
	}
	// It does not start with the machine, so the restart ended what someone started.
	other.checkDrift(t, "after the restarts", "started")
}
