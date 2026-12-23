package main

import (
	"reflect"
	"strings"
	"testing"
)

// stuckImage is an image of a registry on the same machine that takes a connection and
// never answers, so its download goes on for as long as the test needs.
const stuckImage = "127.0.0.1:5999/stuck:1"

// startStuckRegistry starts the registry of stuckImage, until the test ends.
func (m *machine) startStuckRegistry(t *testing.T) {
	t.Helper()
	m.must(t, `sudo systemd-run --quiet --unit stuck-registry python3 -c 'import socket, time; s = socket.create_server(("127.0.0.1", 5999)); time.sleep(3600)'`)
	m.cleanUp(t, "sudo systemctl stop stuck-registry")
	waitUntil(t, "the registry listens on "+m.system, func() bool {
		return strings.Contains(m.must(t, "ss --listening --tcp --numeric"), "127.0.0.1:5999")
	})
}

// download runs a command that gives stuckImage to an app of the machine, and returns
// its operation once the machine downloads that, which never ends.
func (m *machine) download(t *testing.T, command string) listedOperation {
	t.Helper()
	started := answerOf[listedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
	waitUntil(t, m.system+" downloads the image", func() bool {
		return m.run(t, "pgrep --uid nori --full 'podman .*pull .*"+stuckImage+"'").exitCode == 0
	})
	return started
}

// checkNothingWasCreated checks, without asking Nori, that the machine has nothing of a
// creation that was cancelled.
func (m *machine) checkNothingWasCreated(t *testing.T, cancelled listedOperation) {
	t.Helper()
	if now := answerOf[listedOperation](t, m, "operation show "+cancelled.ID); now.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", now.Result, now.Reason)
	}
	if r := m.run(t, "pgrep --uid nori --full --list-full 'podman .*pull '"); r.exitCode == 0 {
		t.Errorf("%s still downloads: %s", m.system, r.stdout)
	}
	// The folder of the units is only there once Nori wrote one.
	left := m.must(t, "sudo find /home/nori -path /home/nori/.local -prune -o -path '*/.config/containers/systemd/nori-*' -print"+
		" && sudo -iu nori podman network ls --quiet --filter name=nori-")
	if left != "" {
		t.Errorf("%s has %s", m.system, left)
	}
}

func TestOperationIsCancelledBetweenMachines(t *testing.T) {
	home := machines[0]
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	home.must(t, "nori project create blog")

	step(t, "while it downloads", func(t *testing.T, m *machine) {
		m.startStuckRegistry(t)
		started := m.download(t, m.create("web", stuckImage))
		if said := m.must(t, "nori operation cancel "+started.ID); !strings.Contains(said, "Cancelled the operation "+started.ID) {
			t.Errorf("operation cancel printed %q", said)
		}
		m.checkNothingWasCreated(t, started)
	})

	step(t, "while the agent is stopped", func(t *testing.T, m *machine) {
		m.startStuckRegistry(t)
		started := m.download(t, m.create("web", stuckImage))
		m.must(t, userSystemctl+"stop nori-agent")
		i.waitForMachine(t, m, false)
		if r := m.run(t, "nori operation cancel "+started.ID); r.exitCode != notKnown {
			t.Errorf("canceling exited with %d, want %d: %s", r.exitCode, notKnown, r.stderr)
		}
		if now := answerOf[listedOperation](t, m, "operation show "+started.ID); now.EndedAt != "" {
			t.Errorf("the operation ended as %s before its machine was back", now.Result)
		}
		m.must(t, userSystemctl+"start nori-agent")
		waitUntil(t, "the operation ends", func() bool {
			return answerOf[listedOperation](t, m, "operation show "+started.ID).EndedAt != ""
		})
		m.checkNothingWasCreated(t, started)
	})

	step(t, "and the name is free", func(t *testing.T, m *machine) {
		m.must(t, m.create("web", webImage))
		web := m.app(t, "web")
		if web.State != "running" {
			t.Errorf("the app is %s, want running", web.State)
		}
		created := answerOf[struct {
			Revision struct {
				Operation string `json:"operation"`
			} `json:"revision"`
		}](t, m, "app show blog/"+m.system+"-web").Revision.Operation
		if r := m.run(t, "nori operation cancel "+created); r.exitCode != conflict {
			t.Errorf("canceling an operation that ended exited with %d, want %d: %s", r.exitCode, conflict, r.stderr)
		}
	})

	step(t, "while it downloads for a change", func(t *testing.T, m *machine) {
		m.startStuckRegistry(t)
		const container = "sudo -iu nori podman ps --quiet --no-trunc --filter label=nori.app"
		before, running := m.app(t, "web"), m.must(t, container)
		started := m.download(t, "nori app change blog/"+m.system+"-web --image "+stuckImage)
		m.must(t, "nori operation cancel "+started.ID)
		if o := answerOf[listedOperation](t, m, "operation show "+started.ID); o.Result != "cancelled" {
			t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
		}
		if now := m.app(t, "web"); !reflect.DeepEqual(now, before) {
			t.Errorf("the app is %+v, want %+v", now, before)
		}
		if now := m.must(t, container); now != running {
			t.Errorf("%s has the container %q, want still %q", m.system, now, running)
		}
	})
}
