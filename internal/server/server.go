// Package server runs the central Nori process.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Config is what a person chooses when starting the server.
type Config struct {
	Listen string   // address to listen on, as host:port
	Hosts  []string // names and addresses that lead to the server, besides its own
	Data   string   // directory of the server's data
}

// Started describes a server that is ready to answer.
type Started struct {
	Address     string
	Public      bool // whether the internet may reach the address
	Fingerprint trust.Fingerprint
	AccessToken string // only on the first start
}

// Run serves until ctx is done. It calls started once, when it is ready to
// answer, and gives up if started fails.
func Run(ctx context.Context, config Config, started func(Started) error) (err error) {
	listener, err := listen(ctx, config.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()

	s, err := store.Open(ctx, config.Data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()

	authority, err := trust.OpenAuthority(ctx, s)
	if err != nil {
		return err
	}
	tlsConfig, err := authority.ServerConfig(config.Hosts)
	if err != nil {
		return err
	}
	address, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		return err
	}
	agents := newConnectedAgents()
	control := access.New(s, authority, agents)
	counting, stopCounting := context.WithCancel(context.WithoutCancel(ctx))
	var counter sync.WaitGroup
	counter.Go(func() { control.CountRefusals(counting) })
	// The last count comes after the server stopped answering, and before the data
	// is closed.
	defer func() { stopCounting(); counter.Wait() }()
	handler, err := api.NewHandler(control, agents, authority, address.String())
	if err != nil {
		return err
	}

	public := isPublic(address.Addr())
	if public {
		if err := control.RecordPublicAddress(ctx, address.String()); err != nil {
			return err
		}
	}
	announce := func(token string) error {
		return started(Started{
			Address:     address.String(),
			Public:      public,
			Fingerprint: authority.Fingerprint(),
			AccessToken: token,
		})
	}
	// Once the token is shown, stopping the server must not lose it.
	created, err := control.CreateFirstToken(context.WithoutCancel(ctx), announce)
	if err != nil {
		return err
	}
	if !created {
		if err := announce(""); err != nil {
			return err
		}
	}

	m := machines{control, agents}
	// Naming a protocol of our own would otherwise turn off HTTP/2.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	return serve(ctx, listener, &http.Server{
		Handler:   handler,
		TLSConfig: tlsConfig,
		Protocols: protocols,
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){
			trust.AgentProtocol: func(_ *http.Server, conn *tls.Conn, _ http.Handler) { m.serve(ctx, conn) },
		},
		ConnState:         func(conn net.Conn, state http.ConnState) { m.ended(ctx, conn, state) },
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	})
}

func listen(ctx context.Context, address string) (net.Listener, error) {
	network := "tcp"
	// Without this, 0.0.0.0 would also mean every IPv6 address.
	if ip, err := netip.ParseAddrPort(address); err == nil && ip.Addr().Is4() {
		network = "tcp4"
	}
	return new(net.ListenConfig).Listen(ctx, network, address)
}

// sharedAddresses are private to a carrier or to a VPN such as Tailscale.
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

// isPublic reports whether the internet may reach an address. That includes the
// unspecified address, which stands for all addresses of the computer.
func isPublic(address netip.Addr) bool {
	address = address.Unmap()
	return !address.IsLoopback() && !address.IsPrivate() && !address.IsLinkLocalUnicast() &&
		!sharedAddresses.Contains(address)
}

func serve(ctx context.Context, listener net.Listener, s *http.Server) error {
	failed := make(chan error, 1)
	go func() { failed <- s.ServeTLS(listener, "", "") }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		// Hang up on the requests that did not end in time. That cancels them,
		// and what they still ask of the data fails once the data is closed.
		return errors.Join(err, s.Close())
	}
	return nil
}
