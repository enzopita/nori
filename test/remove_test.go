package test

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func (c *computer) removeMachine(name string) {
	c.t.Helper()
	if r := c.nori("", "machine", "remove", name); r.exitCode != 0 {
		c.t.Fatalf("machine remove exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestRemovedMachineIsNotListed(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")
	newMachine(t, "5.4.2").join(admin, "db")

	r := admin.nori("", "machine", "remove", "web")
	if want := "Removed the machine web.\n"; r.stdout != want {
		t.Errorf("machine remove printed %q, want %q: %s", r.stdout, want, r.stderr)
	}
	left := admin.machines()
	if len(left) != 1 {
		t.Fatalf("the server has %d machines, want 1: %+v", len(left), left)
	}
	if left[0].Name != "db" {
		t.Errorf("the server has the machine %s, want db", left[0].Name)
	}
}

func TestRemovedMachineIsDisconnected(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")

	admin.removeMachine("web")
	checkRefusedMachine(t, agent.exitCode(), agent.stderr.String())
}

// Someone can copy the certificate of a machine, and connect at the same time.
func TestEveryAgentOfARemovedMachineIsDisconnected(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	first := m.join(admin, "db")
	stolen := newMachine(t, "5.4.2")
	if err := os.CopyFS(stolen.home+"/.local", os.DirFS(m.home+"/.local")); err != nil {
		t.Fatal(err)
	}
	second := stolen.startAgent("agent")

	admin.removeMachine("db")
	checkRefusedMachine(t, first.exitCode(), first.stderr.String())
	checkRefusedMachine(t, second.exitCode(), second.stderr.String())
}

func TestRemovedMachineCannotConnectAgain(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	admin.removeMachine("web")

	r := m.nori("", "agent")
	checkRefusedMachine(t, r.exitCode, r.stderr)
	if r.stdout != "" {
		t.Errorf("the agent said that it is connected: %s", r.stdout)
	}
	if got := admin.machines(); len(got) != 0 {
		t.Errorf("the server has the machines %+v, want none", got)
	}
}

func TestRemovedMachineJoinsAgainOnlyWithANewJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	command := append(admin.addMachine().arguments(t), "--name", "web")
	m := newMachine(t, "5.4.2")
	m.startAgent(command...).stop()
	admin.removeMachine("web")

	r := m.nori("", command...)
	if r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitUnauthenticated)
	}
	if !strings.Contains(r.stderr, "refused the join token") {
		t.Errorf("printed %q, want it to blame the join token", r.stderr)
	}

	agent := m.join(admin, "web")
	admin.waitForMachine("web", true)
	agent.stop()
	m.startAgent("agent")
}

func TestNameOfARemovedMachineCanBeReused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	removed := newMachine(t, "5.4.2")
	removed.join(admin, "web").stop()
	admin.removeMachine("web")
	newMachine(t, "5.4.2").join(admin, "web")

	r := removed.nori("", "agent")
	checkRefusedMachine(t, r.exitCode, r.stderr)
	admin.waitForMachine("web", true)
}

// The agent can end after the server accepted the machine, and before it keeps
// its certificate.
func TestMachineThatLostItsCertificateJoinsAgainOnceRemoved(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	_, body := joinRequest(t, func(r map[string]any) { r["name"] = "web" })
	newTool(t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+admin.addMachine().JoinToken, body)
	admin.removeMachine("web")

	newMachine(t, "5.4.2").join(admin, "web")
	admin.waitForMachine("web", true)
}

func TestAuditLogShowsWhoRemovedAMachine(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "operate"), s)
	m := newMachine(t, "5.4.2")
	agent := m.join(admin, "web")
	start := len(admin.auditLog())

	if r := assistant.nori("", "machine", "remove", "web"); r.exitCode != exitDenied {
		t.Errorf("machine remove exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	admin.removeMachine("web")
	agent.exitCode()
	m.nori("", "agent")

	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "assistant", Action: "remove-machine", Target: "web", Result: "denied"},
		{User: "admin", AccessTokenName: "first", Action: "remove-machine", Target: "web", Result: "success"},
		{Action: "connect-machine", Target: "web", Result: "denied"},
	})
}

func TestMachineRemoveAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")

	r := admin.nori("", "machine", "remove", "web", "--json")
	if got := parseJSON(t, r.stdout)["name"]; got != "web" {
		t.Errorf("machine remove answered %q, want the name web", r.stdout)
	}
}

func TestRemovingAMachineThatCannotBeFoundBlamesTheName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for name, message := range map[string]string{
		"web": "no machine has this name",
		"..":  "cannot be the name of a machine",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "machine", "remove", name)
			if r.exitCode != exitFailure {
				t.Errorf("machine remove exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, message) {
				t.Errorf("printed %q, want it to say %q", r.stderr, message)
			}
		})
	}
}

func TestMachineThatCannotAskItsServerDoesNotJoinAnother(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	_, other := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	s.stop()

	r := m.nori("", append(other.addMachine().arguments(t), "--name", "web")...)
	if r.exitCode != exitFailure {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitFailure)
	}
	if !strings.Contains(r.stderr, m.home+"/.local/share/nori-agent/agent.json") {
		t.Errorf("printed %q, want it to say which file keeps the machine in its server", r.stderr)
	}
	if got := other.machines(); len(got) != 0 {
		t.Errorf("the other server has the machines %+v, want none", got)
	}
}
