package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/trust"
)

// connectedAgents holds the agents that are connected. A machine has two while
// the server has not noticed that the first one ended, while a person runs a
// second one, or if someone copied its certificate. The server uses one of them.
type connectedAgents struct {
	mu       sync.Mutex
	machines map[trust.Fingerprint]*connections
}

// connections are the ones of a machine.
type connections struct {
	open     []*connectedAgent
	accepted *connectedAgent // the only one that the server uses, or nil
	turn     chan struct{}   // has something while the server decides whether to accept an agent
}

type connectedAgent struct {
	*link.Agent
	end  context.CancelCauseFunc // ends the connection
	gone chan struct{}           // closed once the server does not hold the agent anymore
}

func newConnectedAgents() *connectedAgents {
	return &connectedAgents{machines: map[trust.Fingerprint]*connections{}}
}

// add holds an agent until remove is called.
func (a *connectedAgents) add(machine trust.Fingerprint, agent *connectedAgent) (remove func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, found := a.machines[machine]
	if !found {
		m = &connections{turn: make(chan struct{}, 1)}
		a.machines[machine] = m
	}
	m.open = append(m.open, agent)
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		defer close(agent.gone)
		m.open = slices.DeleteFunc(m.open, func(other *connectedAgent) bool { return other == agent })
		if m.accepted == agent {
			m.accepted = nil
		}
		if len(m.open) == 0 {
			delete(a.machines, machine)
		}
	}
}

// connectionsOf returns the ones of a machine with an agent that add holds.
func (a *connectedAgents) connectionsOf(machine trust.Fingerprint) *connections {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.machines[machine]
}

// takeTurn waits until the server does not decide about another agent of the
// machine, and returns what ends the turn of this one. It fails if the agent
// leaves before.
func (a *connectedAgents) takeTurn(ctx context.Context, machine trust.Fingerprint, agent *connectedAgent) (end func(), err error) {
	turn := a.connectionsOf(machine).turn
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-agent.Disconnected():
		return nil, link.ErrDisconnected
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// accept makes an agent the one that the server uses. The one before has to be
// gone.
func (a *connectedAgents) accept(machine trust.Fingerprint, agent *connectedAgent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.machines[machine].accepted = agent
}

// accepted returns the agent that the server uses for a machine, or nil.
func (a *connectedAgents) accepted(machine trust.Fingerprint) *connectedAgent {
	a.mu.Lock()
	defer a.mu.Unlock()
	if m, found := a.machines[machine]; found {
		return m.accepted
	}
	return nil
}

// LastSeen returns when each machine that is connected was last seen.
func (a *connectedAgents) LastSeen() map[trust.Fingerprint]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	lastSeen := map[trust.Fingerprint]time.Time{}
	for machine, m := range a.machines {
		if m.accepted != nil {
			lastSeen[machine] = m.accepted.LastSeen()
		}
	}
	return lastSeen
}

// errRemoved means that a machine was removed while it was connected.
var errRemoved = errors.New("the machine was removed")

// Disconnect ends every connection of a machine that was removed.
func (a *connectedAgents) Disconnect(machine trust.Fingerprint) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if m, found := a.machines[machine]; found {
		for _, agent := range m.open {
			agent.end(errRemoved)
		}
	}
}

// Containers asks the agent of a machine for its containers, and writes to the
// log why a connected one did not answer.
func (a *connectedAgents) Containers(ctx context.Context, machine access.Machine) (containers []api.ContainerDescription, answered bool) {
	agent := a.accepted(machine.Fingerprint)
	if agent == nil {
		return nil, false
	}
	containers, err := agent.Containers(ctx)
	if err != nil {
		if ctx.Err() == nil { // otherwise, whoever asked hung up
			slog.Error("could not list the containers of a machine", "machine", machine.Name, "error", brief(err))
		}
		return nil, false
	}
	return containers, true
}

// of returns the agent that the server uses for a machine, or
// project.ErrMachineOffline.
func (a *connectedAgents) of(machine trust.Fingerprint) (*connectedAgent, error) {
	agent := a.accepted(machine)
	if agent == nil {
		return nil, project.ErrMachineOffline
	}
	return agent, nil
}

// Accept gives an order to the agent of a machine, which writes it down.
func (a *connectedAgents) Accept(ctx context.Context, machine trust.Fingerprint, order app.Order) error {
	agent, err := a.of(machine)
	if err != nil {
		return err
	}
	return briefly(agent.Accept(ctx, order))
}

// Allow lets the agent of a machine carry out an order that it accepted, with what is
// confidential for it.
func (a *connectedAgents) Allow(ctx context.Context, machine trust.Fingerprint, operation string, confidential app.Confidential) error {
	agent, err := a.of(machine)
	if err != nil {
		return err
	}
	return briefly(agent.Allow(ctx, operation, confidential))
}

// Progress asks the agent of a machine how far it is with an operation.
func (a *connectedAgents) Progress(ctx context.Context, machine trust.Fingerprint, operation string, seen int) (app.Progress, error) {
	agent, err := a.of(machine)
	if err != nil {
		return app.Progress{}, err
	}
	progress, err := agent.Progress(ctx, operation, seen)
	return progress, briefly(err)
}

// Confirm tells the agent of a machine that the server has the result of an
// operation.
func (a *connectedAgents) Confirm(ctx context.Context, machine trust.Fingerprint, operation string) error {
	agent, err := a.of(machine)
	if err != nil {
		return err
	}
	return briefly(agent.Confirm(ctx, operation))
}

// States asks the agent of a machine for the states of its apps.
func (a *connectedAgents) States(ctx context.Context, machine trust.Fingerprint) (app.States, error) {
	agent, err := a.of(machine)
	if err != nil {
		return nil, err
	}
	states, err := agent.States(ctx)
	return states, briefly(err)
}

// Logs asks the agent of a machine for lines of the log of an app.
func (a *connectedAgents) Logs(ctx context.Context, machine trust.Fingerprint, query app.LogQuery) (app.Logs, error) {
	agent, err := a.of(machine)
	if err != nil {
		return app.Logs{}, err
	}
	logs, err := agent.Logs(ctx, query)
	if err != nil {
		return app.Logs{}, logsFailure(ctx.Done(), agent, err)
	}
	return logs, nil
}

// FollowLogs asks the agent of a machine for what an app writes from now on, or after
// a position.
func (a *connectedAgents) FollowLogs(ctx context.Context, machine trust.Fingerprint, source app.LogSource, after app.LogPosition) (project.LogStream, error) {
	agent, err := a.of(machine)
	if err != nil {
		return nil, err
	}
	stream, err := agent.FollowLogs(ctx, source, after)
	if err != nil {
		return nil, logsFailure(ctx.Done(), agent, err)
	}
	return logStream{stream, agent, ctx.Done()}, nil
}

// logStream is a log that an agent follows.
type logStream struct {
	*link.LogStream
	agent *connectedAgent
	ended <-chan struct{} // closed once nobody wants the log anymore
}

func (s logStream) Next() (line app.LogLine, more bool, err error) {
	line, more, err = s.LogStream.Next()
	if err != nil {
		return app.LogLine{}, false, logsFailure(s.ended, s.agent, err)
	}
	return line, more, nil
}

// logsFailure is why the agent of a machine did not give a log. It keeps what a
// person can do something about. Nobody asks why once ended is closed.
func logsFailure(ended <-chan struct{}, agent *connectedAgent, err error) error {
	if errors.Is(err, app.ErrLogsUnreadable) {
		return err
	}
	select {
	case <-agent.Disconnected():
		return project.ErrMachineOffline
	case <-ended:
	case <-time.After(endOfConnection):
	}
	return briefly(err)
}

// endOfConnection is more than it takes to notice that a connection ended, once what
// went over it failed.
const endOfConnection = time.Second

// briefly returns an error that says of another one what brief does, for whoever
// writes it to the log later.
func briefly(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(brief(err))
}

// brief is what the log says of an error that an agent can have a part in. Someone
// else may control its machine, and must not be able to fill the log. The end of
// the message stays, because it says what is wrong with what the agent said.
func brief(err error) string {
	const most = 500 // characters of the beginning, and of the end
	message := err.Error()
	if len(message) <= 2*most {
		return message
	}
	return fmt.Sprintf("%s [%d more characters] %s", message[:most], len(message)-2*most, message[len(message)-most:])
}
