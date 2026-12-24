package test

import (
	"context"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/test/silent"
)

// saysNoDecision is what the agent writes when the server neither accepts nor refuses it.
const saysNoDecision = "cannot connect: the server did not accept or refuse the agent within 10s"

// stuck is a server that does with each agent only what a test says.
type stuck struct {
	connections atomic.Int32 // how many agents connected until now
	stop        func()
}

// getsStuck puts a server that is stuck in the place of the one of the test. It has the
// same identity and address.
func (i *interruption) getsStuck(do func(context.Context, *silent.Agent)) *stuck {
	i.t.Helper()
	if !i.server.ended() {
		i.server.stop()
	}
	s := new(stuck)
	end, err := silent.Serve(context.Background(), i.data, i.server.address, func(ctx context.Context, agent *silent.Agent) {
		s.connections.Add(1)
		do(ctx, agent)
	})
	if err != nil {
		i.t.Fatal(err)
	}
	stopped := false
	s.stop = func() {
		i.t.Helper()
		if stopped {
			return
		}
		stopped = true
		if err := end(); err != nil {
			i.t.Error(err)
		}
	}
	i.t.Cleanup(s.stop)
	return s
}

// waitForConnections waits until agents connected a number of times.
func (s *stuck) waitForConnections(t *testing.T, times int32) {
	t.Helper()
	waitAtMost(t, admissionLimit+patience, "the agent connects again", func() bool { return s.connections.Load() >= times })
}

// answers does nothing with an agent, whose connection stays alive.
func answers(ctx context.Context, agent *silent.Agent) { agent.Wait(ctx) }

// changesNumber gives an agent the number of its connection, and then does nothing.
func changesNumber(t *testing.T) func(context.Context, *silent.Agent) {
	t.Helper()
	return func(ctx context.Context, agent *silent.Agent) {
		if err := agent.ChangeNumber(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("the server could not change the number of the agent: %v", err)
		}
		agent.Wait(ctx)
	}
}

// getsBetter puts the server of the test back.
func (i *interruption) getsBetter(s *stuck) {
	i.t.Helper()
	s.stop()
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
}

func TestAgentGivesUpOnAServerThatDoesNotDecide(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	server := i.getsStuck(answers)
	server.waitForConnections(t, 2)
	if !i.agent.said(saysNoDecision) {
		t.Errorf("the agent printed %q, want it to say %q", i.agent.stderr.String(), saysNoDecision)
	}

	i.getsBetter(server)
	i.admin.waitLongerForMachine(admissionLimit+patience, "web", true)
}

// The agent has a number that the server gave it and does not know that it has. Either of
// the last two is right.
func TestAgentComesBackAfterAServerThatGotStuckWhileTheNumberChanged(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	path := strings.TrimSuffix(i.web.agentFile(), "agent.json") + "last-connection.json"
	number := func() string {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	before := number()
	server := i.getsStuck(changesNumber(t))
	server.waitForConnections(t, 2) // the number changes again after it did not change completely
	if number() == before {
		t.Error("the agent does not have the number that the server gave it")
	}

	i.getsBetter(server)
	i.admin.waitLongerForMachine(admissionLimit+patience, "web", true)
	said := i.agent.stderr.String()
	if strings.Contains(said, "refused this machine") {
		t.Errorf("the agent says that the server refused its machine:\n%s", said)
	}
	if strings.Contains(said, saysOldNumber) {
		t.Errorf("the agent shows %q:\n%s", saysOldNumber, said)
	}
}

func TestAgentGivesUpOnAServerThatDoesNotFinishTheHandshake(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.server.stop()
	listener, err := net.Listen("tcp", i.server.address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	first, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close() // both stay open until the test ends, so that the agent hears nothing
	second, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	said := i.agent.stderr.String()
	if want := "not connected to the server"; !strings.Contains(said, want) {
		t.Errorf("the agent shows:\n%s\nwant it to say %q", said, want)
	}
	if strings.Contains(said, saysNoDecision) {
		t.Errorf("the agent shows %q:\n%s", saysNoDecision, said)
	}
}

func TestAgentStopsWhileItWaitsForADecision(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.getsStuck(answers).waitForConnections(t, 1)
	began := time.Now()
	i.agent.stop()
	if took := time.Since(began); took > admissionLimit/2 {
		t.Errorf("the agent took %v to stop, want it not to wait for the server", took)
	}
	if i.agent.said(saysNoDecision) {
		t.Errorf("the agent printed %q, although it had to stop before the limit", i.agent.stderr.String())
	}
}

func TestAcceptedAgentStaysConnectedAfterTheLimit(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")
	time.Sleep(admissionLimit + time.Second) // the limit would end the connection meanwhile
	release()
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
	if said := i.agent.stderr.String(); said != "" {
		t.Errorf("the agent printed %q, want nothing", said)
	}
}

// The service is there although the server is stuck, as if nobody could reach it.
func TestAgentIsInstalledWhileTheServerIsStuck(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.agent.stop()
	server := i.getsStuck(answers)
	ctx, cancel := context.WithTimeout(t.Context(), admissionLimit+patience)
	defer cancel()
	if r := runToEnd(ctx, t, i.web.command(ctx, "agent", "install")); r.exitCode != 0 {
		t.Errorf("agent install exited with %d: %s", r.exitCode, r.stderr)
	}
	i.getsBetter(server)
	i.admin.waitLongerForMachine(admissionLimit+patience, "web", true)
}

func TestAgentFinishesAReplacementWhileTheServerIsStuck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		server           func(context.Context, *silent.Agent)
		variable, result string
	}{
		"and only answers":                  {answers, "A=2", "succeeded"},
		"since it changed the number":       {changesNumber(t), "BROKEN=1", "undone"},
		"and hangs up on whoever connects":  {func(context.Context, *silent.Agent) {}, "A=2", "succeeded"},
		"and hangs up after a sign of life": {func(ctx context.Context, a *silent.Agent) { a.GivesSignOfLife(ctx) }, "BROKEN=1", "undone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--variable", "A=1")
			i.web.failsToRunAppsWith("BROKEN=1")
			started, release := i.changesUntil("starts-held", "--variable", test.variable)
			kill(i.agent.cmd)
			<-i.agent.exited
			server := i.getsStuck(test.server)
			release()

			i.web.startAgentOffline()
			server.waitForConnections(t, 2) // it goes on before it tries again
			i.web.waitForRecord(started.ID, `"outcome"`)
			if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
				t.Errorf("while the server is stuck, the app is %+v, want it to run", state)
			}
			containers, attempts := i.web.containersOf(created.ID), server.connections.Load()
			server.waitForConnections(t, attempts+1)

			i.getsBetter(server)
			waitAtMost(t, admissionLimit+patience, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("the app had %d containers, want the %d from when the operation ended", got, containers)
			}
			i.checkEndedOnce(started.ID)
		})
	}
}

// checkEndedOnce checks that the audit log has the beginning and the end of an operation
// once each. Whoever cancelled it has an entry too.
func (i *interruption) checkEndedOnce(operation string) {
	i.t.Helper()
	var results []string
	entries := i.admin.auditLog()
	for n := range entries {
		if entries[n].Operation == operation && entries[n].Action != "cancel-operation" {
			results = append(results, entries[n].Result)
		}
	}
	if len(results) != 2 {
		i.t.Errorf("the audit log has the operation with the results %v, want one for its beginning and one for its end", results)
	}
}

// The server refuses the agent and then gets stuck. The agent can be a copy, so it does
// not take the silence for an answer.
func TestAgentThatWasRefusedDoesNothingWhileTheServerIsStuck(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	_, release := i.changesUntil("starts-held", "--variable", "A=2")
	i.stopsBothSides()
	release()
	waitUntil(t, "systemd starts the new container", func() bool { return i.web.systemd().appState(appPrefix+created.ID).Active == "active" })
	i.web.losesApp(created.ID)
	containers := i.web.containersOf(created.ID)

	var refused atomic.Bool
	server := i.getsStuck(func(ctx context.Context, agent *silent.Agent) {
		if refused.CompareAndSwap(false, true) {
			agent.Refuse(ctx, link.ErrOldNumber) //nolint:errcheck // the agent hangs up before it answers
			return
		}
		agent.Wait(ctx)
	})
	agent := i.web.startAgentOffline()
	agent.waitForMessage(saysOldNumber)
	server.waitForConnections(t, 3) // the second one ended without a decision
	if !agent.said(saysNoDecision) {
		t.Errorf("the agent printed %q, want it to say %q", agent.stderr.String(), saysNoDecision)
	}
	if got := i.web.containersOf(created.ID); got != containers {
		t.Errorf("the app had %d containers, want the %d from before the refusal", got, containers)
	}
}
