package test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// waitForMachine waits until the list says that a machine is online, or that it
// is offline, and returns what the list says about it.
func (c *computer) waitForMachine(name string, online bool) machine {
	c.t.Helper()
	return c.waitLongerForMachine(patience, name, online)
}

func (c *computer) waitLongerForMachine(limit time.Duration, name string, online bool) machine {
	c.t.Helper()
	var found machine
	waitAtMost(c.t, limit, fmt.Sprintf("the list says that %s has online: %v", name, online), func() bool {
		for _, m := range c.machines() {
			if m.Name == name && m.Online == online {
				found = m
				return true
			}
		}
		return false
	})
	return found
}

// checkSeenBetween checks when a machine was last seen. The list says it in
// whole seconds.
func checkSeenBetween(t *testing.T, m machine, from, to time.Time) {
	t.Helper()
	if m.LastSeen.Before(from.Truncate(time.Second)) {
		t.Errorf("%s was last seen at %v, before %v", m.Name, m.LastSeen, from)
	}
	if m.LastSeen.After(to) {
		t.Errorf("%s was last seen at %v, after %v", m.Name, m.LastSeen, to)
	}
}

func TestMachineIsOnlineWhileItsAgentRuns(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")
	admin.waitForMachine("web", true)

	// Time has to pass since the agent connected, or the time of that would do.
	time.Sleep(2 * time.Second)
	before := time.Now()
	agent.stop()
	after := time.Now()
	checkSeenBetween(t, admin.waitForMachine("web", false), before, after)
}

func TestListKeepsWhenMachinesWereLastSeen(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(s *server){
		"when the server stops":    func(s *server) { s.stop() },
		"when the server is ended": func(s *server) { kill(s.cmd); <-s.exited },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, data := newComputer(t), t.TempDir()
			s := admin.startServer("--data", data, "--listen", ownAddress())
			admin.signIn(s)
			before := time.Now()
			agent := newMachine(t, "5.4.2").join(admin, "web")
			admin.waitForMachine("web", true)
			after := time.Now()

			end(s)
			kill(agent.cmd) // it must not connect to the next server
			<-agent.exited
			admin.startServer("--data", data, "--listen", s.address)
			checkSeenBetween(t, admin.waitForMachine("web", false), before, after.Add(time.Second))
		})
	}
}

func TestMachineThatOnlyJoinedWasLastSeenThen(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	_, body := joinRequest(t, func(r map[string]any) { r["name"] = "web" })
	before := time.Now()
	newTool(t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+admin.addMachine().JoinToken, body)
	after := time.Now()

	checkSeenBetween(t, admin.waitForMachine("web", false), before, after)
}

// noticed is more than it takes to notice that a network failed, which nothing
// announces.
const noticed = 30 * time.Second

// machineInNetwork is a machine that reaches its server at an address that can
// go away. The person uses another one.
type machineInNetwork struct {
	admin   *computer
	machine *computer
	agent   *process
	network *network
}

func joinInNetwork(t *testing.T) machineInNetwork {
	t.Helper()
	s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32"}, "--listen", "0.0.0.0:6674")
	admin := newComputer(t).inNetworkOf(s)
	if r := admin.nori(s.token(), "login", "127.0.0.1:6674"); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
	m := newMachine(t, "5.4.2").inNetworkOf(s)
	agent := m.startAgent(
		"agent", "--server", "10.0.0.1:6674", "--join-token", admin.addMachine().JoinToken, "--name", "web")
	admin.waitForMachine("web", true)
	return machineInNetwork{admin, m, agent, s.network}
}

func (m machineInNetwork) loseNetwork() {
	m.agent.t.Helper()
	m.network.change("ip", "address", "del", "10.0.0.1/32", "dev", "lo")
}

func TestMachineThatLosesTheNetworkGoesOffline(t *testing.T) {
	t.Parallel()
	web := joinInNetwork(t)
	before := time.Now()
	web.loseNetwork()
	lost := time.Now()
	offline := web.admin.waitLongerForMachine(noticed, "web", false)
	// The agent can have been silent for some time before.
	checkSeenBetween(t, offline, before.Add(-noticed), lost)
}

func TestAgentNoticesThatItLostTheNetwork(t *testing.T) {
	t.Parallel()
	web := joinInNetwork(t)
	web.loseNetwork()
	waitAtMost(t, noticed, "the agent notices", func() bool {
		return strings.Contains(web.agent.stderr.String(), "stopped answering")
	})
}

func TestMachineComesBackWithTheNetwork(t *testing.T) {
	t.Parallel()
	web := joinInNetwork(t)
	web.loseNetwork()
	web.admin.waitLongerForMachine(noticed, "web", false)
	web.network.change("ip", "address", "add", "10.0.0.1/32", "dev", "lo")
	web.admin.waitLongerForMachine(noticed, "web", true)
}
