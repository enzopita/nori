package server

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/trust"
)

// connectedAgents holds the agents that are connected, by the fingerprint of the
// certificate of their machine. A machine has two while the server has not
// noticed that the first one ended, or while a person runs a second one.
type connectedAgents struct {
	mu   sync.Mutex
	open map[string][]*link.Agent // the newest last
}

func newConnectedAgents() *connectedAgents {
	return &connectedAgents{open: map[string][]*link.Agent{}}
}

// add holds an agent until remove is called.
func (a *connectedAgents) add(machine trust.Fingerprint, agent *link.Agent) (remove func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := string(machine[:])
	a.open[key] = append(a.open[key], agent)
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.open[key] = slices.DeleteFunc(a.open[key], func(other *link.Agent) bool { return other == agent })
		if len(a.open[key]) == 0 {
			delete(a.open, key)
		}
	}
}

// newest returns the agent that connected last from a machine, if there is one.
func (a *connectedAgents) newest(machine access.Machine) (agent *link.Agent, connected bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	open := a.open[string(machine.Fingerprint)]
	if len(open) == 0 {
		return nil, false
	}
	return open[len(open)-1], true
}

// Containers asks the agent of a machine for its containers, and writes to the
// log why a connected one did not answer.
func (a *connectedAgents) Containers(ctx context.Context, machine access.Machine) (containers []api.ContainerDescription, answered bool) {
	agent, connected := a.newest(machine)
	if !connected {
		return nil, false
	}
	containers, err := agent.Containers(ctx)
	if err != nil {
		if ctx.Err() == nil { // otherwise, whoever asked hung up
			slog.Error("could not list the containers of a machine", "machine", machine.Name, "error", err)
		}
		return nil, false
	}
	return containers, true
}
