package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/trust"
)

// lastSeenInterval is how often the server keeps when a connected machine was
// last seen, for a server that then ends without warning.
const lastSeenInterval = time.Minute

// serveMachine keeps the connection of an agent open until the agent hangs up,
// its machine is removed, or ctx is done.
func serveMachine(ctx context.Context, control *access.Control, agents *connectedAgents, conn *tls.Conn) {
	err := keepMachine(ctx, control, agents, conn)
	if err != nil && ctx.Err() == nil && !errors.Is(err, errRemoved) {
		slog.Error("an agent was disconnected", "address", conn.RemoteAddr(), "error", brief(err))
	}
}

func keepMachine(ctx context.Context, control *access.Control, agents *connectedAgents, conn *tls.Conn) error {
	fingerprint, err := trust.AgentOf(conn)
	if err != nil {
		return err
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer agent.Close()
	err = followMachine(ctx, control, agents, fingerprint, agent)
	if errors.Is(err, access.ErrUnauthenticated) || errors.Is(err, errRemoved) {
		_ = agent.Refuse(ctx) //nolint:errcheck // the agent hears it when it connects again
	}
	return err
}

// followMachine keeps what the server shows of a machine up to date, until the
// agent hangs up. It returns errRemoved if the machine is removed before that.
func followMachine(ctx context.Context, control *access.Control, agents *connectedAgents, fingerprint trust.Fingerprint, agent *link.Agent) (err error) {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	// The machine can be removed at any moment. Holding the agent before asking
	// for the machine leaves none in which its connection would stay.
	held := &connectedAgent{Agent: agent, end: end}
	defer agents.add(fingerprint, held)()
	defer func() {
		// Stopping the server must not lose when it last saw the machine.
		saveErr := control.SawMachine(context.WithoutCancel(ctx), fingerprint, agent.LastSeen())
		err = errors.Join(err, context.Cause(ctx), saveErr)
	}()
	// The certificate alone is not enough: the server must still know the
	// machine. Until then, it asks nothing of the agent.
	if err := control.AuthenticateMachine(ctx, fingerprint); err != nil {
		return err
	}
	// The first call tells the agent that it is connected. Whoever reads that can
	// already ask for its containers.
	agents.accept(held)
	machine, err := agent.Describe(ctx)
	if err != nil {
		return err
	}
	if err := control.UpdateMachine(ctx, fingerprint, machine.Architecture, string(machine.PodmanVersion)); err != nil {
		return err
	}
	for {
		select {
		case <-agent.Disconnected():
			return nil
		case <-ctx.Done():
			return nil
		case <-time.After(lastSeenInterval):
			// The machine stays connected if this fails, because it is kept again
			// later.
			if err := control.SawMachine(ctx, fingerprint, agent.LastSeen()); err != nil {
				slog.Error("could not keep when a machine was last seen", "error", err)
			}
		}
	}
}
