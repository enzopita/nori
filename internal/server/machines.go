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
func serveMachine(ctx context.Context, control *access.Control, conn *tls.Conn) {
	err := keepMachine(ctx, control, conn)
	if err != nil && ctx.Err() == nil && !errors.Is(err, access.ErrMachineRemoved) {
		slog.Error("an agent was disconnected", "address", conn.RemoteAddr(), "error", err)
	}
}

func keepMachine(ctx context.Context, control *access.Control, conn *tls.Conn) error {
	fingerprint, err := trust.AgentOf(conn)
	if err != nil {
		return err
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer agent.Close()
	// The certificate alone is not enough: the server must still know the
	// machine. Until then, it asks nothing of the agent.
	connected, connection, err := control.Connect(ctx, fingerprint, agent.LastSeen)
	if err == nil {
		// Stopping the server must not lose when it last saw the machine.
		err = errors.Join(followMachine(connected, connection, agent), connection.Disconnect(context.WithoutCancel(ctx)))
	}
	if errors.Is(err, access.ErrUnauthenticated) || errors.Is(err, access.ErrMachineRemoved) {
		_ = agent.Refuse(ctx) //nolint:errcheck // the agent hears it when it connects again
	}
	return err
}

// followMachine keeps what the server shows of a machine up to date, until the
// agent hangs up or ctx is done, whose cause it then returns.
func followMachine(ctx context.Context, connection *access.Connection, agent *link.Agent) error {
	machine, err := agent.Describe(ctx)
	if err != nil {
		return errors.Join(err, context.Cause(ctx))
	}
	if err := connection.Describe(ctx, machine.Architecture, string(machine.PodmanVersion)); err != nil {
		return errors.Join(err, context.Cause(ctx))
	}
	for {
		select {
		case <-agent.Disconnected():
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(lastSeenInterval):
			// The machine stays connected if this fails, because it is kept again
			// later.
			if err := connection.SaveLastSeen(ctx); err != nil {
				slog.Error("could not keep when a machine was last seen", "error", err)
			}
		}
	}
}
