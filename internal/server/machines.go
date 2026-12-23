package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/trust"
)

// updateInterval is how often the server keeps what it shows of a machine that
// stays connected: which Podman it has, because an agent runs for months and
// Podman is updated meanwhile, and when it was last seen, for a server that then
// ends without warning.
const updateInterval = 30 * time.Second

// machines serves the machines whose agents connect.
type machines struct {
	control  *access.Control
	projects *project.Manager
	agents   *connectedAgents
}

// serve keeps the connection of an agent open until the agent hangs up, its
// machine is removed, or ctx is done.
func (m machines) serve(ctx context.Context, conn *tls.Conn) {
	err := m.keep(ctx, conn)
	if err != nil && ctx.Err() == nil && !errors.Is(err, errRemoved) {
		slog.Error("an agent was disconnected", "address", conn.RemoteAddr(), "error", brief(err))
	}
}

func (m machines) keep(ctx context.Context, conn *tls.Conn) error {
	fingerprint, err := trust.AgentOf(conn)
	if err != nil {
		return err
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer agent.Close()
	err = m.follow(ctx, fingerprint, agent)
	if why := toldTo(err); why != nil {
		_ = agent.Refuse(ctx, why) //nolint:errcheck // the agent hears it when it connects again
	}
	return err
}

// toldTo returns what an agent hears of why its connection ended, or nil if the
// server did not refuse it.
func toldTo(err error) error {
	switch {
	case errors.Is(err, access.ErrUnauthenticated), errors.Is(err, errRemoved):
		return link.ErrRefused
	case errors.Is(err, errAnotherAgent):
		return link.ErrAnotherAgent
	case errors.Is(err, access.ErrOldNumber):
		return link.ErrOldNumber
	case errors.Is(err, access.ErrMissingOperation):
		return link.ErrMissingOperation
	default:
		return nil
	}
}

// ended records an agent that the server refused before it could serve it.
func (m machines) ended(ctx context.Context, conn net.Conn, state http.ConnState) {
	secured, ok := conn.(*tls.Conn)
	if !ok || state != http.StateClosed || !trust.Refused(ctx, secured) {
		return
	}
	if err := m.control.RefuseMachine(ctx); err != nil {
		slog.Error("could not record that an agent was refused", "address", conn.RemoteAddr(), "error", err)
	}
}

var (
	// errAnotherAgent means that an agent was refused because the one that the
	// server uses for its machine gave a sign of life.
	errAnotherAgent = errors.New("another agent of the machine is connected")
	// errNoSignOfLife is why the connection of an agent ended when another one of
	// its machine connected.
	errNoSignOfLife = errors.New("another agent of the machine connected, and this one gave no sign of life")
)

// admit accepts an agent of a machine that the server knows, if the machine has no
// other that answers, and if the agent has everything of the last connection. It
// decides about one agent of a machine at a time. It returns the operations of the
// agent.
func (m machines) admit(ctx context.Context, fingerprint trust.Fingerprint, name string, agent *connectedAgent) (app.Kept, error) {
	endTurn, err := m.agents.takeTurn(ctx, fingerprint, agent)
	if err != nil {
		return nil, err
	}
	defer endTurn()
	if first := m.agents.accepted(fingerprint); first != nil {
		if first.GivesSignOfLife(ctx) {
			return nil, errors.Join(errAnotherAgent, m.control.RefuseAnotherAgent(ctx, fingerprint, name))
		}
		if ctx.Err() != nil {
			return nil, context.Cause(ctx) // nobody waited for the first one to answer
		}
		first.end(errNoSignOfLife)
		<-first.gone
	}
	shown, err := agent.Number(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := agent.Kept(ctx)
	if err != nil {
		return nil, err
	}
	next, err := m.control.NextNumber(ctx, fingerprint, name, shown, kept)
	if err != nil {
		return nil, err
	}
	// If the connection breaks from here until the server knows that the agent has
	// the number, either of the two is right the next time.
	if err := agent.KeepNumber(ctx, next); err != nil {
		return nil, err
	}
	if err := m.control.KeptNumber(ctx, fingerprint, next); err != nil {
		return nil, err
	}
	m.agents.accept(fingerprint, agent)
	return kept, nil
}

// follow keeps what the server shows of a machine up to date, until the agent
// hangs up. It returns errRemoved if the machine is removed before that.
func (m machines) follow(ctx context.Context, fingerprint trust.Fingerprint, agent *link.Agent) (err error) {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	// The machine can be removed at any moment. Holding the agent before asking
	// for the machine leaves none in which its connection would stay.
	held := &connectedAgent{Agent: agent, end: end, gone: make(chan struct{})}
	defer m.agents.add(fingerprint, held)()
	defer func() { err = errors.Join(err, context.Cause(ctx)) }()
	// The certificate alone is not enough: the server must still know the
	// machine. Until then, it asks nothing of the agent.
	name, err := m.control.AuthenticateMachine(ctx, fingerprint)
	if err != nil {
		return err
	}
	kept, err := m.admit(ctx, fingerprint, name, held)
	if err != nil {
		return err
	}
	defer func() {
		// Stopping the server must not lose when it last saw the machine.
		err = errors.Join(err, m.control.SawMachine(context.WithoutCancel(ctx), fingerprint, agent.LastSeen()))
	}()
	// The first call about the machine tells the agent that it is connected. Whoever
	// reads that can already ask for its containers.
	if err := m.update(ctx, fingerprint, agent); err != nil {
		return err
	}
	if err := m.projects.Connected(ctx, fingerprint, held, kept); err != nil {
		return err
	}
	for {
		select {
		case <-agent.Disconnected():
			return nil
		case <-ctx.Done():
			return nil
		case <-time.After(updateInterval):
			// The machine stays connected if one of these fails, as while its Podman
			// is being updated, because both happen again later.
			if err := m.update(ctx, fingerprint, agent); err != nil && ctx.Err() == nil {
				slog.Error("could not ask a machine what it has now", "machine", name, "error", brief(err))
			}
			if err := m.control.SawMachine(ctx, fingerprint, agent.LastSeen()); err != nil {
				slog.Error("could not keep when a machine was last seen", "error", err)
			}
		}
	}
}

// update asks a machine what it has now, and keeps the answer.
func (m machines) update(ctx context.Context, fingerprint trust.Fingerprint, agent *link.Agent) error {
	description, err := agent.Describe(ctx)
	if err != nil {
		return err
	}
	return m.control.UpdateMachine(ctx, fingerprint, description.Architecture, string(description.PodmanVersion))
}
