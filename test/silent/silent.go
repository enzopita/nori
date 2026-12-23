// Package silent is a server that agents connect to, and that then does with them only
// what a test says. It has the data of a server of nori, so the agents take it for theirs.
// It keeps each connection alive, as a server that is stuck does.
package silent

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Agent is an agent that connected.
type Agent struct {
	*link.Agent
	machine trust.Fingerprint
	control *access.Control
}

// ChangeNumber does what a server does before it accepts an agent, up to the moment when
// the agent has the number of the connection. The server does not hear that it has it.
func (a *Agent) ChangeNumber(ctx context.Context) error {
	name, err := a.control.AuthenticateMachine(ctx, a.machine)
	if err != nil {
		return err
	}
	shown, err := a.Number(ctx)
	if err != nil {
		return err
	}
	kept, err := a.Kept(ctx)
	if err != nil {
		return err
	}
	next, err := a.control.NextNumber(ctx, a.machine, name, shown, kept)
	if err != nil {
		return err
	}
	return a.KeepNumber(ctx, next)
}

// Wait does nothing with the agent until it hangs up.
func (a *Agent) Wait(ctx context.Context) {
	select {
	case <-a.Disconnected():
	case <-ctx.Done():
	}
}

// server is what every connection shares.
type server struct {
	control *access.Control
	config  *tls.Config
	do      func(context.Context, *Agent)
}

// Serve listens on an address with the identity of the server that has its data in a
// directory, which must not run. It calls do once for each agent that connects, and hangs
// up on the agent when do returns. Stop ends the connections and waits for each do, whose
// context ends then.
func Serve(ctx context.Context, data, address string, do func(context.Context, *Agent)) (stop func() error, err error) {
	kept, err := store.Open(ctx, data)
	if err != nil {
		return nil, err
	}
	s, listener, err := open(ctx, kept, address)
	if err != nil {
		return nil, errors.Join(err, kept.Close())
	}
	s.do = do
	ctx, cancel := context.WithCancel(ctx)
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return // stop closed it
			}
			serving.Go(func() { s.serve(ctx, tls.Server(conn, s.config)) })
		}
	})
	return func() error {
		cancel()
		err := listener.Close()
		serving.Wait()
		return errors.Join(err, kept.Close())
	}, nil
}

func open(ctx context.Context, kept *store.Store, address string) (*server, net.Listener, error) {
	authority, err := trust.OpenAuthority(ctx, kept)
	if err != nil {
		return nil, nil, err
	}
	config, err := authority.ServerConfig(nil)
	if err != nil {
		return nil, nil, err
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, nil, err
	}
	return &server{control: access.New(kept, authority, nil), config: config}, listener, nil
}

// serve does with one agent what a test says. Someone who is not an agent gets no answer.
func (s *server) serve(ctx context.Context, conn *tls.Conn) {
	defer conn.Close()
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := conn.HandshakeContext(handshake); err != nil {
		return
	}
	machine, err := trust.AgentOf(conn)
	if err != nil {
		return
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return
	}
	defer agent.Close()
	s.do(ctx, &Agent{agent, machine, s.control})
}
