// Package server runs the central Nori process.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// How long the server waits for a caller, with or without an access token. The
// connection of an agent has neither limit once it is open: link says when it
// ends.
const (
	// requestTimeout is how long a request can take to arrive as a whole. In HTTP/2,
	// it counts from when the header arrived.
	requestTimeout = 10 * time.Second
	// answerTimeout is how long a caller can take to have the whole answer, from
	// when the header of its request arrived. A client of nori waits as long.
	answerTimeout = 30 * time.Second
	// idleTimeout is how long a connection stays open without a request. In HTTP/2,
	// a request that takes too long ends without its connection, which others can
	// share, and a header that stops halfway is not a request yet. So this is what
	// ends their connection.
	idleTimeout = 2 * time.Minute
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
	AccessToken string   // only on the first start
	Exposed     []string // files with the data, or with its key, that other users can read
}

// garbagePercent is how much garbage the server lets pile up, compared with the memory
// that it uses. Go lets it reach 100 by itself, and then the garbage of many callers
// exceeds the budget of memory. The server has little to do, so it can look more often.
const garbagePercent = 30

// maxProcessors is how many processors the server uses at the same time. Go keeps free
// memory for each one, which it does not always give back, so an idle server would need
// more on a larger machine. The server has little to do, and two are enough for it.
const maxProcessors = 2

// Run serves until ctx is done. It calls started once, when it is ready to
// answer, and gives up if started fails.
func Run(ctx context.Context, config Config, started func(Started) error) (err error) {
	debug.SetGCPercent(garbagePercent)
	runtime.GOMAXPROCS(min(runtime.GOMAXPROCS(0), maxProcessors))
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
	// The last count of refusals, and what else runs here, come after the server
	// stopped answering, and before the data is closed.
	work := background.NewGroup(ctx)
	defer work.Stop()
	if err := work.Go(control.CountRefusals); err != nil {
		return err
	}
	projects := project.New(control, agents, work)
	handler, err := api.NewHandler(control, projects, agents, authority, address.String())
	if err != nil {
		return err
	}
	if err := projects.Resume(ctx); err != nil {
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
			Exposed:     s.Exposed(),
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

	// Stopping waits for the requests to end, and the lasting ones would not. They end
	// before the agents hang up, or their callers would hear that a machine went offline.
	connected, disconnect := context.WithCancel(context.WithoutCancel(ctx))
	defer disconnect()
	context.AfterFunc(ctx, func() {
		control.EndLasting()
		disconnect()
	})
	m := machines{control, projects, agents}
	// Naming a protocol of our own would otherwise turn off HTTP/2.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	httpServer := &http.Server{
		Handler:   handler,
		TLSConfig: tlsConfig,
		Protocols: protocols,
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){
			trust.AgentProtocol: func(_ *http.Server, conn *tls.Conn, _ http.Handler) { m.serve(connected, conn) },
		},
		ConnState:    func(conn net.Conn, state http.ConnState) { m.ended(ctx, conn, state) },
		ReadTimeout:  requestTimeout,
		WriteTimeout: answerTimeout,
		// In HTTP/2, the connection of a caller that reads nothing at all could not
		// end otherwise.
		HTTP2:       &http.HTTP2Config{WriteByteTimeout: answerTimeout},
		IdleTimeout: idleTimeout,
	}
	return serve(ctx, listener, httpServer)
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
