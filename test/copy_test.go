package test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

// backUpAgent copies what the agent of a machine keeps, as a backup does, or
// someone who steals it.
func (c *computer) backUpAgent() (backup string) {
	c.t.Helper()
	backup = c.t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(filepath.Dir(c.agentFile()))); err != nil {
		c.t.Fatal(err)
	}
	return backup
}

// restoreAgent replaces what the agent of a machine keeps with a backup.
func (c *computer) restoreAgent(backup string) {
	c.t.Helper()
	data := filepath.Dir(c.agentFile())
	if err := os.RemoveAll(data); err != nil {
		c.t.Fatal(err)
	}
	if err := os.CopyFS(data, os.DirFS(backup)); err != nil {
		c.t.Fatal(err)
	}
}

// newCopy returns another machine, whose agent has a backup of the one of a
// machine.
func newCopy(t *testing.T, backup string) *computer {
	t.Helper()
	m := newMachine(t, "5.4.2")
	m.restoreAgent(backup)
	return m
}

// saysAnotherIsConnected is what the agent writes when the server refuses it
// because another one is connected.
const saysAnotherIsConnected = "another agent of this machine is connected"

func TestSecondAgentIsRefusedWhileTheFirstOneAnswers(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	first := m.join(admin, "web")
	start := len(admin.auditLog())

	second := newCopy(t, m.backUpAgent()).startAgentOffline()
	second.waitForMessage(saysAnotherIsConnected)
	if said := second.stdout.String(); said != "" {
		t.Errorf("the second agent said that it is connected: %s", said)
	}
	if said := first.stderr.String(); said != "" {
		t.Errorf("the first agent printed %q", said)
	}
	if !admin.machines()[0].Online {
		t.Error("the machine is offline")
	}
	checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Target: "web", Result: "denied"}})
}

func TestSecondAgentTakesThePlaceOfAFirstOneThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	first := m.join(admin, "web")
	first.signal(syscall.SIGSTOP)

	second := newCopy(t, m.backUpAgent()).startAgentOffline()
	second.waitFor(connectedPattern)
	admin.waitForMachine("web", true)

	first.signal(syscall.SIGCONT)
	first.waitForMessage(saysAnotherIsConnected)
}

func TestMachineComesBackWhileTheServerStillHasItsBrokenConnection(t *testing.T) {
	t.Parallel()
	web := joinInNetwork(t)
	start := len(web.admin.auditLog())
	// Nothing reaches the server, not even the end of the connection.
	web.loseNetwork()
	kill(web.agent.cmd)
	<-web.agent.exited
	web.network.change("ip", "address", "add", "10.0.0.1/32", "dev", "lo")
	web.machine.startAgent("agent")

	web.admin.waitForMachine("web", true)
	checkEntries(t, web.admin.auditLog()[start:], nil)
}

// saysOldNumber is what the agent writes when the server refuses it because it
// does not have the number of the last connection.
const saysOldNumber = "does not have the number of the last connection"

func TestAgentRestoredFromBeforeTheLastConnectionIsRefused(t *testing.T) {
	t.Parallel()
	for name, connections := range map[string]int{"which was the first one": 0, "which was not the first one": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			m := newMachine(t, "5.4.2")
			m.join(admin, "web").stop()
			backup := m.backUpAgent()
			if connections == 0 {
				// What a machine has right after it joined.
				if err := os.Remove(filepath.Join(backup, "last-connection.json")); err != nil {
					t.Fatal(err)
				}
			}
			m.startAgent("agent").stop()
			start := len(admin.auditLog())

			m.restoreAgent(backup)
			agent := m.startAgentOffline()
			agent.waitForMessage(saysOldNumber)
			if said := agent.stdout.String(); said != "" {
				t.Errorf("the agent said that it is connected: %s", said)
			}
			if said := agent.stderr.String(); !strings.Contains(said, "nori machine accept web") {
				t.Errorf("the agent printed %q, want it to say how to let it in", said)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Target: "web", Result: "denied"}})
			if said := s.stderr.String(); !strings.Contains(said, "does not have the number of the last connection") {
				t.Errorf("the server printed %q, want it to say why it refused the agent", said)
			}
		})
	}
}

func TestAgentRestoredFromTheLastConnectionComesBack(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	agent := m.join(admin, "web")
	backup := m.backUpAgent()
	agent.stop()

	m.restoreAgent(backup)
	m.startAgent("agent")
	admin.waitForMachine("web", true)
}

func TestMachineIsRefusedAfterACopyOfItConnected(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	stolen := newCopy(t, m.backUpAgent())
	stolen.startAgent("agent").stop()

	m.startAgentOffline().waitForMessage(saysOldNumber)
}

func TestConnectionThatBreaksWhileTheNumberChangesDoesNotLockTheAgentOut(t *testing.T) {
	t.Parallel()
	for name, hangsUp := range map[string]hostile.HangsUp{
		"before the agent keeps it":             hostile.BeforeItKeepsTheNumber,
		"before the agent says that it kept it": hostile.BeforeItSaysThatItKeptTheNumber,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			web := &hostile.Machine{
				Certificate: admin.joinByHand(s, "web"), Answers: map[string]string{hostile.Description: hostile.HonestMachine},
			}
			stop := connectHostile(t, s, web)
			admin.waitForMachine("web", true)
			stop()
			admin.waitForMachine("web", false)
			before := web.LastConnection
			start := len(admin.auditLog())

			web.HangsUp = hangsUp
			for range 2 { // the number changes again after it did not change completely
				failures := strings.Count(s.stderr.String(), "an agent was disconnected")
				stop = connectHostile(t, s, web)
				waitUntil(t, "the server notices", func() bool {
					return strings.Count(s.stderr.String(), "an agent was disconnected") > failures
				})
				stop()
			}
			if kept := web.LastConnection != before; kept != (hangsUp == hostile.BeforeItSaysThatItKeptTheNumber) {
				t.Errorf("the agent kept another number: %v", kept)
			}
			web.HangsUp = hostile.Never
			t.Cleanup(connectHostile(t, s, web))
			admin.waitForMachine("web", true)
			checkEntries(t, admin.auditLog()[start:], nil)
		})
	}
}

func TestOnlyOneOfTheAgentsThatConnectAtTheSameTimeIsAccepted(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	certificate := admin.joinByHand(s, "web")
	answers := map[string]string{hostile.Description: hostile.HonestMachine}
	start := len(admin.auditLog())

	asked, goOn := make(chan struct{}), make(chan struct{})
	first := &hostile.Machine{Certificate: certificate, Answers: answers, Delay: func() { close(asked); <-goOn }}
	t.Cleanup(connectHostile(t, s, first))
	<-asked
	t.Cleanup(connectHostile(t, s, &hostile.Machine{Certificate: certificate, Answers: answers}))
	// Nothing shows that the second one waits. This only gives the server the time to
	// accept it as well.
	time.Sleep(500 * time.Millisecond)
	close(goOn)

	waitUntil(t, "the server refuses the second one", func() bool { return len(admin.auditLog()) > start })
	admin.waitForMachine("web", true)
	checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Target: "web", Result: "denied"}})
}

func TestAgentWithADamagedNumberSaysWhatToDo(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	path := filepath.Join(filepath.Dir(m.agentFile()), "last-connection.json")
	m.write(path, "{", 0o600)

	agent := m.startAgentOffline()
	agent.waitForMessage("Delete it, and an administrator can let this agent in: nori machine accept web")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	agent.waitForMessage(saysOldNumber)
}
