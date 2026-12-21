// Package link lets a server call its agents. An agent opens the connection and
// keeps it open, and then answers the calls that the server makes over it, so
// that no machine needs an open port. No other package knows what goes over the
// connection.
package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/api"
)

// The operations that an agent offers. The list is fixed, and none of them runs
// a command that the server chooses.
const describePath = "/v1/machine"

const (
	// callTimeout is how long an agent has to answer a call.
	callTimeout = 10 * time.Second
	// maxAnswer is far more than an answer takes, and far less than what would
	// fill the memory of the server.
	maxAnswer = 1 << 20
)

// ErrDisconnected means that a connection ended before anyone asked for it.
var ErrDisconnected = errors.New("the connection ended")

// Serve answers the calls of the server over a connection that the agent opened,
// until ctx is done or the connection ends, which is ErrDisconnected. It calls accepted
// once, on the first call, because a server calls only an agent that it accepts.
// It gives up if accepted fails.
func Serve(ctx context.Context, conn net.Conn, machine api.MachineDescription, accepted func() error) error {
	watched := watch(conn)
	defer watched.Close()

	var first sync.Once
	failed := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+describePath, func(w http.ResponseWriter, _ *http.Request) {
		first.Do(func() {
			if err := accepted(); err != nil {
				failed <- err
			}
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(machine) //nolint:errcheck // it fails when the connection ended, which ends Serve
	})
	s := &http.Server{Handler: mux, Protocols: http2Only(), ReadHeaderTimeout: callTimeout}
	defer s.Close()
	go s.Serve(&listener{conn: watched, closed: make(chan struct{})}) //nolint:errcheck // it ends with the connection, which says why

	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	case <-watched.closed:
		return watched.reason()
	}
}

// Agent is an agent that is connected to the server.
type Agent struct {
	conn *watchedConn
	http *http.ClientConn
}

// Open returns the agent on the other side of a connection. Closing the agent
// closes the connection.
func Open(ctx context.Context, conn net.Conn) (*Agent, error) {
	watched := watch(conn)
	transport := &http.Transport{
		Protocols:   http2Only(),
		DialContext: func(context.Context, string, string) (net.Conn, error) { return watched, nil },
	}
	client, err := transport.NewClientConn(ctx, "http", "agent:80")
	if err != nil {
		return nil, errors.Join(err, watched.Close())
	}
	return &Agent{conn: watched, http: client}, nil
}

// Close disconnects the agent.
func (a *Agent) Close() error { return a.http.Close() }

// Wait returns when the connection ends, or when ctx is done.
func (a *Agent) Wait(ctx context.Context) {
	select {
	case <-a.conn.closed:
	case <-ctx.Done():
	}
}

// Describe asks the agent about its machine. The answer is safe to show, even if
// someone else controls the machine.
func (a *Agent) Describe(ctx context.Context) (api.MachineDescription, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent"+describePath, http.NoBody)
	if err != nil {
		return api.MachineDescription{}, err
	}
	response, err := a.http.RoundTrip(request)
	if err != nil {
		return api.MachineDescription{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return api.MachineDescription{}, fmt.Errorf("the agent answered %s", response.Status)
	}
	var machine api.MachineDescription
	if err := json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(&machine); err != nil {
		return api.MachineDescription{}, err
	}
	if err := machine.Check(); err != nil {
		return api.MachineDescription{}, err
	}
	return machine, nil
}

// http2Only lets many calls share one connection. The connection is encrypted
// already, so HTTP does not encrypt it again.
func http2Only() *http.Protocols {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	return protocols
}

// watchedConn is a connection that tells when it ends, and why. HTTP keeps both
// to itself.
type watchedConn struct {
	net.Conn
	closed chan struct{}
	close  func() error

	mu  sync.Mutex
	err error // why reading failed first
}

func watch(conn net.Conn) *watchedConn {
	w := &watchedConn{Conn: conn, closed: make(chan struct{})}
	w.close = sync.OnceValue(func() error {
		defer close(w.closed)
		return conn.Close()
	})
	return w
}

func (w *watchedConn) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	if err != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.err == nil {
			w.err = err
		}
	}
	return n, err
}

func (w *watchedConn) Close() error { return w.close() }

func (w *watchedConn) reason() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil || errors.Is(w.err, io.EOF) {
		return ErrDisconnected
	}
	return fmt.Errorf("%w: %w", ErrDisconnected, w.err)
}

// listener hands over one connection that exists already, because http.Server
// takes connections only from a listener. It listens on nothing.
type listener struct {
	conn   net.Conn
	handed bool
	closed chan struct{}
}

func (l *listener) Accept() (net.Conn, error) {
	if !l.handed {
		l.handed = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

// Close is called once: http.Server sees to it. It then waits for Accept, before
// it closes the connection.
func (l *listener) Close() error {
	close(l.closed)
	return nil
}

func (l *listener) Addr() net.Addr { return l.conn.LocalAddr() }
