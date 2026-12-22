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
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/trust"
)

// connectedAgents holds the agents that are connected, by the fingerprint of the
// certificate of their machine. A machine has two while the server has not
// noticed that the first one ended, while a person runs a second one, or if
// someone copied its certificate.
type connectedAgents struct {
	mu   sync.Mutex
	open map[string][]*connectedAgent // the newest last
}

type connectedAgent struct {
	*link.Agent
	end      context.CancelCauseFunc // ends the connection
	accepted bool                    // whether the server knows its machine: until then, nobody uses it
}

func newConnectedAgents() *connectedAgents {
	return &connectedAgents{open: map[string][]*connectedAgent{}}
}

// add holds an agent until remove is called.
func (a *connectedAgents) add(machine trust.Fingerprint, agent *connectedAgent) (remove func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := string(machine[:])
	a.open[key] = append(a.open[key], agent)
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.open[key] = slices.DeleteFunc(a.open[key], func(other *connectedAgent) bool { return other == agent })
		if len(a.open[key]) == 0 {
			delete(a.open, key)
		}
	}
}

func (a *connectedAgents) accept(agent *connectedAgent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	agent.accepted = true
}

// newest returns the agent that connected last from a machine, if there is one.
func (a *connectedAgents) newest(machine access.Machine) (agent *link.Agent, connected bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, agent := range slices.Backward(a.open[string(machine.Fingerprint)]) {
		if agent.accepted {
			return agent.Agent, true
		}
	}
	return nil, false
}

// LastSeen returns when each machine that is connected was last seen.
func (a *connectedAgents) LastSeen() map[string]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	machines := map[string]time.Time{}
	for key, agents := range a.open {
		for _, agent := range agents {
			if at := agent.LastSeen(); agent.accepted && at.After(machines[key]) {
				machines[key] = at
			}
		}
	}
	return machines
}

// errRemoved means that a machine was removed while it was connected.
var errRemoved = errors.New("the machine was removed")

// Disconnect ends every connection of a machine that was removed.
func (a *connectedAgents) Disconnect(fingerprint []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, agent := range a.open[string(fingerprint)] {
		agent.end(errRemoved)
	}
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
			slog.Error("could not list the containers of a machine", "machine", machine.Name, "error", brief(err))
		}
		return nil, false
	}
	return containers, true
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
