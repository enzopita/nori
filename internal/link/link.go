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
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/api"
)

// The operations that an agent offers. The list is fixed: none of them changes
// anything on the machine, or runs a command that the server chooses.
const (
	describePath   = "/v1/machine"
	containersPath = "/v1/containers"
)

const (
	// callTimeout is how long an agent has to answer a call. Podman takes less
	// than a second on a small machine that is busy, and a person may be waiting.
	callTimeout = 5 * time.Second
	// maxAnswer is far more than an answer takes, and far less than what would
	// fill the memory of the server.
	maxAnswer = 1 << 20
)

// ErrDisconnected means that a connection ended before anyone asked for it.
var ErrDisconnected = errors.New("the connection ended")

// Machine is what an agent tells the server about its machine.
type Machine struct {
	Description api.MachineDescription
	// Containers reads the containers whenever the server asks for them.
	Containers func(ctx context.Context) ([]api.ContainerDescription, error)
}

// Serve answers the calls of the server over a connection that the agent opened,
// until ctx is done or the connection ends, which is ErrDisconnected. It calls accepted
// once, on the first call, because a server calls only an agent that it accepts.
// It gives up if accepted fails.
func Serve(ctx context.Context, conn net.Conn, machine Machine, accepted func() error) error {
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
		writeAnswer(w, machine.Description)
	})
	mux.HandleFunc("GET "+containersPath, func(w http.ResponseWriter, r *http.Request) {
		containers, err := machine.Containers(r.Context())
		if err != nil {
			slog.Error("could not answer the server", "error", err)
			http.Error(w, "the agent failed, and its log says why", http.StatusInternalServerError)
			return
		}
		writeAnswer(w, containers)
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

func writeAnswer(w http.ResponseWriter, answer any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer) //nolint:errcheck // it fails when the server hung up, and nobody is there to tell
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
	machine, err := ask[api.MachineDescription](ctx, a, describePath)
	if err != nil {
		return api.MachineDescription{}, err
	}
	if err := machine.Check(); err != nil {
		return api.MachineDescription{}, err
	}
	return machine, nil
}

// Containers asks the agent for the containers of its machine. The answer is safe
// to show, even if someone else controls the machine.
func (a *Agent) Containers(ctx context.Context) ([]api.ContainerDescription, error) {
	containers, err := ask[[]api.ContainerDescription](ctx, a, containersPath)
	if err != nil {
		return nil, err
	}
	for _, container := range containers {
		if err := container.Check(); err != nil {
			return nil, err
		}
	}
	return containers, nil
}

// ask calls an operation of the agent and returns its answer, or only an error.
func ask[T any](ctx context.Context, a *Agent, path string) (T, error) {
	var answer, nothing T
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent"+path, http.NoBody)
	if err != nil {
		return nothing, err
	}
	response, err := a.http.RoundTrip(request)
	if err != nil {
		return nothing, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nothing, fmt.Errorf("the agent answered %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(&answer); err != nil {
		return nothing, err
	}
	return answer, nil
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
