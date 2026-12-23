package main

import (
	"strings"
	"testing"
)

// appOnMachine is what a machine has of an app, without asking Nori.
type appOnMachine struct {
	unit       string
	variables  string // which the container has
	secrets    string // of Podman, by name
	invocation string // changes each time that the app starts
}

func (m *machine) hasOf(t *testing.T, app listedApp) appOnMachine {
	t.Helper()
	service := "nori-app-" + app.ID
	return appOnMachine{
		unit:       m.must(t, "sudo -iu nori cat .config/containers/systemd/"+service+".container"),
		variables:  m.must(t, "sudo -iu nori podman exec "+service+" printenv A SECRET"),
		secrets:    m.must(t, "sudo -iu nori podman secret ls --format '{{.Name}}' | grep "+app.ID+" | sort"),
		invocation: m.property(t, service, "InvocationID"),
	}
}

// waitForAttempts waits until the agent of a machine tried some more times to reach a
// server that is away. It goes on with an operation before it says so.
func (m *machine) waitForAttempts(t *testing.T, since int) {
	t.Helper()
	waitUntil(t, "the agent of "+m.system+" tries to connect", func() bool { return m.failedAttempts(t) >= since+3 })
}

func (m *machine) failedAttempts(t *testing.T) int {
	t.Helper()
	return strings.Count(m.logOf(t, "nori-agent"), "not connected to the server")
}

// The backup says that the agent is in the middle of a change of each app. All of them
// ended since, and some of the apps have a newer configuration now.
func TestRestoredAgentKeepsTheConfigurationOfTheApps(t *testing.T) {
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	// variables are the ones of a change. The text of the second one needs a secret of Podman.
	variables := func(value string) string { return " -e A=" + value + " -e $'SECRET=" + value + `\xef\xbf\xbf'` }
	apps := []struct {
		name    string
		held    moment // while the agent was backed up
		changes bool   // whether it changes again after that
	}{
		{"stopping-newer", beforeItStops, true},
		{"starting-newer", beforeItStarts, true},
		{"stopping", beforeItStops, false},
		{"starting", beforeItStarts, false},
	}
	type onMachine struct {
		backup     string
		listed     [4]listedApp
		operations [4]string // which the backup has in the middle
		releases   []func(*testing.T)
		has        [4]appOnMachine
	}
	home := machines[0]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, machines...)
	on := map[*machine]*onMachine{}
	for _, m := range machines {
		i.join(t, m)
		on[m] = &onMachine{}
	}
	home.must(t, "nori project create blog")

	step(t, "begin the changes", func(t *testing.T, m *machine) {
		o := on[m]
		var create []string
		for _, a := range apps {
			create = append(create, m.create(a.name, webImage)+variables("1"))
		}
		m.together(t, create...)
		for n, a := range apps {
			o.listed[n] = m.app(t, a.name)
			o.releases = append(o.releases, m.hold(t, o.listed[n], a.held))
			o.operations[n] = m.beginChange(t, a.name, variables("2"))
		}
		for n, a := range apps {
			m.waitForMoment(t, o.listed[n], a.held)
		}
	})
	for _, m := range machines {
		on[m].backup = m.backUp(t, "middle")
	}
	step(t, "end them, and change some of the apps again", func(t *testing.T, m *machine) {
		o := on[m]
		for _, release := range o.releases {
			release(t)
		}
		var change []string
		for n, a := range apps {
			m.must(t, "nori operation watch "+o.operations[n])
			if a.changes {
				change = append(change, m.change(a.name, variables("3")))
			}
		}
		m.together(t, change...)
		for n := range apps {
			o.has[n] = m.hasOf(t, o.listed[n])
		}
	})
	// check checks that the apps are as they were. Only a restart of the machine starts them
	// again.
	check := func(t *testing.T, m *machine, startedAgain bool) {
		t.Helper()
		for n, a := range apps {
			t.Run(a.name, func(t *testing.T) {
				waitUntil(t, "the app runs", func() bool { return m.property(t, "nori-app-"+on[m].listed[n].ID, "ActiveState") == "active" })
				now, want := m.hasOf(t, on[m].listed[n]), on[m].has[n]
				if now.unit != want.unit {
					t.Errorf("the unit of the app is\n%s\nwant\n%s", now.unit, want.unit)
				}
				if now.variables != want.variables {
					t.Errorf("the app has the variables %q, want %q", now.variables, want.variables)
				}
				if now.secrets != want.secrets {
					t.Errorf("the app has the secrets %q, want %q", now.secrets, want.secrets)
				}
				if now.invocation != want.invocation && !startedAgain {
					t.Error("the app started again")
				}
			})
		}
	}
	waitUntilClosed := func(t *testing.T, m *machine) {
		t.Helper()
		waitUntil(t, "the agent of "+m.system+" hears that the changes ended", func() bool {
			for _, id := range on[m].operations {
				if !m.record(t, id).Closed {
					return false
				}
			}
			return true
		})
	}

	home.must(t, userSystemctl+"disable --now nori-server")
	step(t, "restore it without the server", func(t *testing.T, m *machine) {
		before := m.failedAttempts(t)
		m.restore(t, on[m].backup)
		m.waitForAttempts(t, before)
		check(t, m, false)
	})
	step(t, "and restart the machine", func(t *testing.T, m *machine) {
		before := m.failedAttempts(t)
		m.restart(t)
		m.waitForAttempts(t, before)
		check(t, m, true)
	})
	home.must(t, "sudo systemctl start private-network && "+userSystemctl+"enable --now nori-server")
	step(t, "and the server is back", func(t *testing.T, m *machine) {
		waitUntilClosed(t, m)
		check(t, m, true)
		for n := range apps {
			on[m].has[n] = m.hasOf(t, on[m].listed[n])
		}
	})
	step(t, "and restore it with the server", func(t *testing.T, m *machine) {
		m.restore(t, on[m].backup)
		waitUntil(t, "the server refuses the agent of "+m.system, func() bool { return i.isRefused(t, m) })
		check(t, m, false)
	})
	for _, m := range machines {
		home.must(t, "nori machine accept --yes "+m.system)
	}
	step(t, "and accept it", func(t *testing.T, m *machine) {
		waitUntilClosed(t, m)
		check(t, m, false)
	})
}
