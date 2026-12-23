package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

// backUp keeps a copy of the data of the agent on the machine, and returns where.
func (m *machine) backUp(t *testing.T, name string) (path string) {
	t.Helper()
	path = "/home/nori/" + name + ".tar"
	m.must(t, "sudo -iu nori tar --create --file "+path+" --directory "+agentData+" .")
	m.cleanUp(t, "sudo rm -f "+path)
	return path
}

// restore stops the agent, replaces its data with a backup, and starts it.
func (m *machine) restore(t *testing.T, backup string) {
	t.Helper()
	m.must(t, userSystemctl+"stop nori-agent && sudo rm -rf "+agentData+" && sudo -iu nori mkdir -m 700 "+agentData+
		" && sudo -iu nori tar --extract --file "+backup+" --directory "+agentData+" && "+userSystemctl+"start nori-agent")
}

// startCopy runs an agent on this machine with a backup of the one of another.
func (m *machine) startCopy(t *testing.T, of *machine, backup string) {
	t.Helper()
	const data = "/home/nori/copy"
	content := of.must(t, "sudo cat "+backup)
	r := m.runWith(t, "sudo -iu nori mkdir -m 700 "+data+" && sudo -iu nori tar --extract --directory "+data, strings.NewReader(content), nil)
	if r.exitCode != 0 {
		t.Fatalf("cannot copy the agent: %s", r.stderr)
	}
	m.must(t, "sudo systemd-run --quiet --user --machine nori@.host --unit nori-copy nori agent --data "+data)
	m.cleanUp(t, userSystemctl+"stop nori-copy; sudo rm -rf "+data)
}

// cleanUp runs a shell command when the test ends, after its context was canceled.
func (m *machine) cleanUp(t *testing.T, command string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if _, err := m.execute(ctx, command, nil, nil); err != nil {
			t.Error(err)
		}
	})
}

func TestServerTalksToOneAgentOfAMachine(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t); m.createImage(t) })
	i := install(t, home, pair...)
	i.join(t, home)
	i.join(t, other)
	other.startContainer(t, "web")
	old := other.backUp(t, "old")
	other.must(t, userSystemctl+"restart nori-agent") // this connection is newer than the backup
	i.waitForMachine(t, other, true)
	home.startCopy(t, other, old)

	// refusals counts the agents that the server refused. The audit log counts the
	// ones that repeat only once an hour, and when the server stops.
	refusals := func(t *testing.T) int {
		t.Helper()
		log := home.logOf(t, "nori-server")
		return strings.Count(log, "another agent of the machine is connected") +
			strings.Count(log, "does not have the number of the last connection")
	}
	checkNothingRefused := func(t *testing.T, before int) {
		t.Helper()
		if now := refusals(t); now != before {
			t.Errorf("the server refused %d agents", now-before)
		}
	}

	t.Run("and refuses a copy while the first one is connected", func(t *testing.T) {
		waitUntil(t, "the copy says so", func() bool {
			return strings.Contains(home.logOf(t, "nori-copy"), "another agent of this machine is connected")
		})
		if !i.isListed(t, other, true) {
			t.Errorf("%s is offline", other.system)
		}
		if refusals(t) == 0 {
			t.Error("the log of the server does not say that it refused the copy")
		}
		list := answerOf[containerList](t, home, "container list")
		if want := other.podmanContainers(t); !slices.Equal(list.Containers, want) {
			t.Errorf("container list has:\n%v\nwant the ones of the first agent:\n%v", list.Containers, want)
		}
		if want := (auditEntry{Action: "connect-machine", Target: other.system, Result: "denied"}); !slices.Contains(i.auditLog(t), want) {
			t.Errorf("the audit log has no %+v", want)
		}
	})
	t.Run("and an old copy after the first one is gone", func(t *testing.T) {
		other.must(t, userSystemctl+"stop nori-agent")
		waitUntil(t, "the list says why "+other.system+" is offline", func() bool { return i.isRefused(t, other) })
		t.Logf("the copy wrote:\n%s", home.logOf(t, "nori-copy"))
		if want := "does not have the number of the last connection"; !strings.Contains(home.logOf(t, "nori-copy"), want) {
			t.Errorf("the copy does not say that it %s", want)
		}
		r := home.run(t, "nori machine list")
		t.Logf("nori machine list printed:\n%s%s", r.stdout, r.stderr)

		other.must(t, userSystemctl+"start nori-agent")
		i.waitForMachine(t, other, true)
		home.must(t, userSystemctl+"stop nori-copy")
	})
	t.Run("and an agent restored from before the last connection, until it is accepted", func(t *testing.T) {
		other.restore(t, old)
		waitUntil(t, "the list says why "+other.system+" is offline", func() bool { return i.isRefused(t, other) })
		if r := home.run(t, "nori machine accept "+other.system); r.exitCode == 0 {
			t.Error("machine accept needs no --yes outside a terminal")
		}
		if !i.isRefused(t, other) {
			t.Error("the agent was accepted without --yes")
		}
		t.Log(home.must(t, "nori machine accept --yes "+other.system))
		began := time.Now()
		i.waitForMachine(t, other, true)
		t.Logf("online %v after it was accepted", time.Since(began).Round(time.Second))
	})
	t.Run("but not one restored from during the last connection", func(t *testing.T) {
		before := refusals(t)
		other.restore(t, other.backUp(t, "current"))
		i.waitForMachine(t, other, true)
		checkNothingRefused(t, before)
	})
	t.Run("nor one whose first connection broke without a trace", func(t *testing.T) {
		before := refusals(t)
		silent := func() int { return strings.Count(home.logOf(t, "nori-server"), "this one gave no sign of life") }
		noticed := silent()
		// Only the packets of this connection are lost, so the server does not hear
		// that it ended, and the next one works.
		other.must(t, `port=$(sudo ss --no-header --tcp --numeric state established '( dport = :6674 )' | awk '{sub(/.*:/, "", $3); print $3}')
			sudo ip rule add pref 1 ipproto tcp sport "$port" blackhole`)
		other.cleanUp(t, "sudo ip rule delete pref 1")
		other.must(t, "sudo kill -KILL "+other.property(t, "nori-agent", "MainPID"))
		waitUntil(t, "the server gives up on the first connection", func() bool { return silent() > noticed })
		i.waitForMachine(t, other, true)
		checkNothingRefused(t, before)
	})
	t.Run("nor one that ends at any moment, or whose server does", func(t *testing.T) {
		before := refusals(t)
		for round := range 10 {
			// The agent connects some moments after it starts.
			moment := fmt.Sprintf("sleep %.2f; ", 0.05*float64(round))
			other.must(t, userSystemctl+"restart nori-agent; "+moment+userSystemctl+"kill --signal KILL nori-agent")
			i.waitForMachine(t, other, true)
			home.must(t, userSystemctl+"restart nori-agent") // an agent that lost its server many times waits longer
			home.must(t, userSystemctl+"restart nori-server; "+moment+userSystemctl+"kill --signal KILL nori-server")
			waitUntil(t, "the server answers", func() bool { return home.run(t, "nori whoami").exitCode == 0 })
			for _, m := range pair {
				i.waitForMachine(t, m, true)
			}
		}
		checkNothingRefused(t, before)
	})
	t.Run("nor one whose machine loses power right after the number changed", func(t *testing.T) {
		before := refusals(t)
		for range 2 {
			number := other.must(t, "sudo cat "+agentData+"/last-connection.json")
			other.must(t, userSystemctl+"restart nori-agent")
			waitUntil(t, "the number changes", func() bool {
				return other.must(t, "sudo cat "+agentData+"/last-connection.json") != number
			})
			other.losePower(t)
			i.waitForMachine(t, other, true)
		}
		checkNothingRefused(t, before)
	})
	t.Run("nor one whose connection breaks while the number changes", func(t *testing.T) {
		before := refusals(t)
		other.must(t, userSystemctl+"stop nori-agent")
		i.waitForMachine(t, other, false)
		taken := other.takeOver(t)
		taken.Answers = map[string]string{hostile.Description: hostile.HonestMachine, hostile.Containers: "[]"}
		for name, moment := range map[string]hostile.HangsUp{
			"before the agent keeps it":             hostile.BeforeItKeepsTheNumber,
			"before the agent says that it kept it": hostile.BeforeItSaysThatItKeptTheNumber,
		} {
			t.Run(name, func(t *testing.T) {
				taken.HangsUp = moment
				disconnected := func() int { return strings.Count(home.logOf(t, "nori-server"), "an agent was disconnected") }
				count := disconnected()
				stop := other.connectHostile(t, home, taken)
				waitUntil(t, "the server notices", func() bool { return disconnected() > count })
				stop()

				taken.HangsUp = hostile.Never
				stop = other.connectHostile(t, home, taken)
				i.waitForMachine(t, other, true)
				stop()
				i.waitForMachine(t, other, false)
			})
		}
		checkNothingRefused(t, before)
	})
	t.Run("and asks in a terminal before it accepts one", func(t *testing.T) {
		other.must(t, userSystemctl+"start nori-agent") // the number changed without it
		waitUntil(t, "the list says why "+other.system+" is offline", func() bool { return i.isRefused(t, other) })
		r := home.runWith(t, "nori machine accept "+other.system, nil, strings.NewReader("yes\n"))
		t.Logf("the terminal shows:\n%s", r.stdout)
		if r.exitCode != 0 {
			t.Errorf("machine accept exited with %d", r.exitCode)
		}
		if !strings.Contains(r.stdout, "[y/N]") {
			t.Error("the terminal does not ask")
		}
		i.waitForMachine(t, other, true)
	})
	t.Run("the audit log has who accepted them", func(t *testing.T) {
		accepted := 0
		for _, entry := range i.auditLog(t) {
			if entry == (auditEntry{User: "admin", AccessToken: "first", Action: "accept-machine", Target: other.system, Result: "success"}) {
				accepted++
			}
		}
		if accepted != 2 {
			t.Errorf("the audit log has %d accepted agents, want 2", accepted)
		}
	})
	step(t, "no journal has a secret", func(t *testing.T, m *machine) { m.checkLog(t) })
}
