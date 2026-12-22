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
// or ctx is done.
func serveMachine(ctx context.Context, control *access.Control, conn *tls.Conn) {
	err := keepMachine(ctx, control, conn)
	if err != nil && ctx.Err() == nil {
		slog.Error("an agent was disconnected", "address", conn.RemoteAddr(), "error", err)
	}
}

func keepMachine(ctx context.Context, control *access.Control, conn *tls.Conn) (err error) {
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
	connection, err := control.Connect(ctx, fingerprint, agent.LastSeen)
	if errors.Is(err, access.ErrUnauthenticated) {
		_ = agent.Refuse(ctx) //nolint:errcheck // the agent hears it when it connects again
	}
	if err != nil {
		return err
	}
	// Stopping the server must not lose when it last saw the machine.
	defer func() { err = errors.Join(err, connection.Disconnect(context.WithoutCancel(ctx))) }()
	machine, err := agent.Describe(ctx)
	if err != nil {
		return err
	}
	if err := connection.Describe(ctx, machine.Architecture, string(machine.PodmanVersion)); err != nil {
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
			if err := connection.SaveLastSeen(ctx); err != nil {
				slog.Error("could not keep when a machine was last seen", "address", conn.RemoteAddr(), "error", err)
			}
		}
	}
}
