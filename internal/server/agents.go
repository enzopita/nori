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

// Of returns the agent that the server uses for a machine, or
// project.ErrMachineOffline.
func (a *connectedAgents) Of(machine trust.Fingerprint) (project.Agent, error) {
	agent := a.accepted(machine)
	if agent == nil {
		return nil, project.ErrMachineOffline
	}
	select {
	case <-agent.Disconnected():
		return nil, project.ErrMachineOffline // it leaves once the server kept when it saw it
	default:
		return agent, nil
	}
}

// The errors of these methods are for the log.

func (a *connectedAgent) Accept(ctx context.Context, order app.Order) error {
	return briefly(a.Agent.Accept(ctx, order))
}

func (a *connectedAgent) Cancel(ctx context.Context, operation string) error {
	return briefly(a.Agent.Cancel(ctx, operation))
}

func (a *connectedAgent) StopJob(ctx context.Context, operation string) error {
	return briefly(a.Agent.StopJob(ctx, operation))
}

func (a *connectedAgent) Allow(ctx context.Context, operation string, confidential app.Confidential) error {
	return briefly(a.Agent.Allow(ctx, operation, confidential))
}

func (a *connectedAgent) Progress(ctx context.Context, operation string, seen int) (app.Progress, error) {
	progress, err := a.Agent.Progress(ctx, operation, seen)
	if err != nil {
		return app.Progress{}, briefly(err)
	}
	return progress, nil
}

func (a *connectedAgent) CloseOperation(ctx context.Context, operation string) error {
	return briefly(a.Agent.CloseOperation(ctx, operation))
}

func (a *connectedAgent) UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error) {
	used, err := a.Agent.UsedPorts(ctx, ports)
	if err != nil {
		return nil, briefly(err)
	}
	return used, nil
}

func (a *connectedAgent) States(ctx context.Context, recorded app.Recorded) (app.Statuses, error) {
	statuses, err := a.Agent.States(ctx, recorded)
	if err != nil {
		return app.Statuses{}, briefly(err)
	}
	return statuses, nil
}

// CheckAgain ends the connection, which the agent then opens again.
func (a *connectedAgent) CheckAgain(why error) { a.end(why) }

// Logs asks the agent for lines of the log of an app.
func (a *connectedAgent) Logs(ctx context.Context, query app.LogQuery) (app.Logs, error) {
	logs, err := a.Agent.Logs(ctx, query)
	if err != nil {
		return app.Logs{}, logsFailure(ctx.Done(), a, err)
	}
	return logs, nil
}

// FollowLogs asks the agent for what an app writes from now on, or after a position.
func (a *connectedAgent) FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition) (project.LogStream, error) {
	stream, err := a.Agent.FollowLogs(ctx, source, after)
	if err != nil {
		return nil, logsFailure(ctx.Done(), a, err)
	}
	return logStream{stream, a, ctx.Done()}, nil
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

// briefError says of another error what brief does.
type briefError struct{ error }

func (e briefError) Error() string { return brief(e.error) }

func (e briefError) Unwrap() error { return e.error }

// briefly returns an error for whoever writes it to the log later.
func briefly(err error) error {
	if err == nil {
		return nil
	}
	return briefError{err}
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
	return fmt.Sprintf("%s [characters left out: %d] %s", message[:most], len(message)-2*most, message[len(message)-most:])
}
