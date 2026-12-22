package server

import (
	"context"
	"crypto/tls"
	"log/slog"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/trust"
)

// serveMachine keeps the connection of an agent open until the agent hangs up,
// or ctx is done.
func serveMachine(ctx context.Context, control *access.Control, agents *connectedAgents, conn *tls.Conn) {
	err := keepMachine(ctx, control, agents, conn)
	if err != nil && ctx.Err() == nil {
		slog.Error("an agent was disconnected", "address", conn.RemoteAddr(), "error", err)
	}
}

func keepMachine(ctx context.Context, control *access.Control, agents *connectedAgents, conn *tls.Conn) error {
	fingerprint, err := trust.AgentOf(conn)
	if err != nil {
		return err
	}
	// The certificate alone is not enough: the server must still know the
	// machine. Until then, it asks nothing of the agent.
	if err := control.AuthenticateMachine(ctx, fingerprint); err != nil {
		return err
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer agent.Close()
	// The first call tells the agent that it is connected. Whoever reads that can
	// already ask for its containers.
	defer agents.add(fingerprint, agent)()
	machine, err := agent.Describe(ctx)
	if err != nil {
		return err
	}
	if err := control.UpdateMachine(ctx, fingerprint, machine.Architecture, string(machine.PodmanVersion)); err != nil {
		return err
	}
	agent.Wait(ctx)
	return nil
}
