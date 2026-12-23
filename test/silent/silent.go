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

	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Serve listens on an address with the identity of the server that has its data in a
// directory, which must not run. It calls do once for each agent that connects, and hangs
// up on the agent when do returns. Stop ends the connections and waits for each do, whose
// context ends then.
func Serve(ctx context.Context, data, address string, do func(context.Context, *link.Agent)) (stop func() error, err error) {
	config, err := identity(ctx, data)
	if err != nil {
		return nil, err
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return // stop closed it
			}
			serving.Go(func() { serve(ctx, tls.Server(conn, config), do) })
		}
	})
	return func() error {
		cancel()
		err := listener.Close()
		serving.Wait()
		return err
	}, nil
}

// identity returns how the server that has its data in a directory proves who it is.
func identity(ctx context.Context, data string) (_ *tls.Config, err error) {
	kept, err := store.Open(ctx, data)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, kept.Close()) }()
	authority, err := trust.OpenAuthority(ctx, kept)
	if err != nil {
		return nil, err
	}
	return authority.ServerConfig(nil)
}

// serve does with one agent what a test says. Someone who is not an agent gets no answer.
func serve(ctx context.Context, conn *tls.Conn, do func(context.Context, *link.Agent)) {
	defer conn.Close()
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := conn.HandshakeContext(handshake); err != nil {
		return
	}
	if _, err := trust.AgentOf(conn); err != nil {
		return
	}
	agent, err := link.Open(ctx, conn)
	if err != nil {
		return
	}
	defer agent.Close()
	do(ctx, agent)
}

// Wait does nothing with an agent until it hangs up.
func Wait(ctx context.Context, agent *link.Agent) {
	select {
	case <-agent.Disconnected():
	case <-ctx.Done():
	}
}
