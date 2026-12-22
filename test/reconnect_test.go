package test

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// startAgentOffline starts an agent whose server it cannot use.
func (c *computer) startAgentOffline() *process {
	c.t.Helper()
	return start(c.t, c.command(context.Background(), "agent"))
}

// waitForMessage waits until the process prints a message for people.
func (p *process) waitForMessage(message string) {
	p.t.Helper()
	waitUntil(p.t, "nori prints "+message, func() bool { return strings.Contains(p.stderr.String(), message) })
}

// checkRefusedMachine checks how an agent ends when its server does not accept
// its machine.
func checkRefusedMachine(t *testing.T, exitCode int, stderr string) {
	t.Helper()
	if exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d", exitCode, exitUnauthenticated)
	}
	if !strings.Contains(stderr, "refused this machine") {
		t.Errorf("the agent printed %q, want it to say that the server refused the machine", stderr)
	}
}

func TestMachineComesBackWhenItsServerDoes(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	newMachine(t, "5.4.2").join(admin, "web")
	admin.waitForMachine("web", true)

	s.stop()
	admin.startServer("--data", data, "--listen", s.address)
	admin.waitForMachine("web", true)
}

func TestAgentThatStartsBeforeItsServerConnectsLater(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	s.stop()

	agent := m.startAgentOffline()
	agent.waitForMessage(s.address)
	admin.startServer("--data", data, "--listen", s.address)
	agent.waitFor(connectedPattern)
}

func TestAgentWaitsLongerBetweenAttempts(t *testing.T) {
	t.Parallel()
	admin := newComputer(t)
	s := admin.startServer("--listen", ownAddress())
	admin.signIn(s)
	newMachine(t, "5.4.2").join(admin, "web")
	s.stop()

	listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(netip.MustParseAddrPort(s.address)))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var attempts []time.Time
	for len(attempts) < 4 {
		if err := listener.SetDeadline(time.Now().Add(patience)); err != nil {
			t.Fatal(err)
		}
		conn, err := listener.Accept()
		if err != nil {
			t.Fatalf("the agent tried %d times: %v", len(attempts), err)
		}
		attempts = append(attempts, time.Now())
		conn.Close()
	}
	for i := 2; i < len(attempts); i++ {
		before, now := attempts[i-1].Sub(attempts[i-2]), attempts[i].Sub(attempts[i-1])
		if now <= before {
			t.Errorf("the agent waited %v and then %v, want it to wait longer each time", before, now)
		}
	}
}

func TestAgentStopsWhileItWaitsToConnect(t *testing.T) {
	t.Parallel()
	admin := newComputer(t)
	s := admin.startServer("--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	s.stop()

	agent := m.startAgentOffline()
	agent.waitForMessage(s.address)
	agent.stop()
}

func TestJoinedAgentOutlastsAnImpostor(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	certificate := forgedCertificate(t, publicCertificates(t, s.address)...)
	s.stop()

	i := startImpostor(t, s.address, certificate)
	agent := m.startAgentOffline()
	agent.waitForMessage("this is not the server")
	i.checkReceivedNothing(t)

	admin.startServer("--data", data, "--listen", s.address)
	agent.waitFor(connectedPattern)
}
