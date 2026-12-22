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
	refusePath     = "/v1/refusal"
)

const (
	// callTimeout is how long an agent has to answer a call. Podman takes less
	// than a second on a small machine that is busy, and a person may be waiting.
	callTimeout = 5 * time.Second
	// maxAnswer is far more than an answer takes, and far less than what would
	// fill the memory of the server.
	maxAnswer = 1 << 20
	// refusalTimeout is how long an agent that is refused can take to hear it.
	refusalTimeout = 2 * time.Second
	// silence is how long one side lets the other be silent before it asks for a
	// sign of life, and patience is how long it then waits for it. A network that
	// fails announces nothing, so this is how both notice.
	silence  = 10 * time.Second
	patience = 10 * time.Second
)

// ErrDisconnected means that a connection ended before anyone asked for it.
var ErrDisconnected = errors.New("the connection ended")

// ErrRefused means that the server does not accept the machine of the agent.
var ErrRefused = errors.New("the server refused this machine")

// errSilent is why a connection ended if the network failed.
var errSilent = errors.New("the other side stopped answering")

// Machine is what an agent tells the server about its machine.
type Machine struct {
	// The server asks for both again and again, and each reads what the machine
	// has at that moment.
	Describe   func(ctx context.Context) (api.MachineDescription, error)
	Containers func(ctx context.Context) ([]api.ContainerDescription, error)
}

// Serve answers the calls of the server over a connection that the agent opened,
// until ctx is done, the connection ends, which is ErrDisconnected, or the server
// refuses the machine, which is ErrRefused. It calls accepted once, when it first
// answers what the server asks about the machine, because the server asks only an
// agent that it accepts. It gives up if accepted fails.
func Serve(ctx context.Context, conn net.Conn, machine Machine, accepted func() error) error {
	watched := watch(conn)
	defer watched.Close()

	var first sync.Once
	failed := make(chan error, 1)
	fail := func(err error) {
		select {
		case failed <- err:
		default: // it gives up already
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+refusePath, func(w http.ResponseWriter, _ *http.Request) {
		fail(ErrRefused)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+describePath, func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, func(ctx context.Context) (api.MachineDescription, error) {
			description, err := machine.Describe(ctx)
			if err != nil {
				return api.MachineDescription{}, err
			}
			first.Do(func() {
				if err := accepted(); err != nil {
					fail(err)
				}
			})
			return description, nil
		})
	})
	mux.HandleFunc("GET "+containersPath, func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, machine.Containers)
	})
	s := &http.Server{Handler: mux, Protocols: http2Only(), HTTP2: signsOfLife(), ReadHeaderTimeout: callTimeout}
	defer s.Close()
	go s.Serve(&listener{conn: watched, closed: make(chan struct{})}) //nolint:errcheck // it ends with the connection, which says why

	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	case <-watched.closed:
	}
	// A server that refuses the machine also hangs up.
	select {
	case err := <-failed:
		return err
	default:
		return watched.reason()
	}
}

// answer answers a call with what read returns.
func answer[T any](w http.ResponseWriter, r *http.Request, read func(context.Context) (T, error)) {
	found, err := read(r.Context())
	if err != nil {
		slog.Error("could not answer the server", "error", err)
		http.Error(w, "the agent failed, and its log says why", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(found) //nolint:errcheck // it fails when the server hung up, and nobody is there to tell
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
		HTTP2:       signsOfLife(),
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

// Disconnected is closed when the connection ends.
func (a *Agent) Disconnected() <-chan struct{} { return a.conn.closed }

// LastSeen returns when the agent last sent something.
func (a *Agent) LastSeen() time.Time { return a.conn.lastRead() }

// Refuse tells the agent that the server does not accept its machine, so that it
// stops connecting. It is for the caller to close the agent, which can fail to
// hear it.
func (a *Agent) Refuse(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refusalTimeout)
	defer cancel()
	response, err := a.call(ctx, http.MethodPost, refusePath)
	if err != nil {
		return err
	}
	return response.Body.Close()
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
	response, err := a.call(ctx, http.MethodGet, path)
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

// call asks something of the agent. The caller closes the answer.
func (a *Agent) call(ctx context.Context, method, path string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, http.NoBody)
	if err != nil {
		return nil, err
	}
	return a.http.RoundTrip(request)
}

// http2Only lets many calls share one connection. The connection is encrypted
// already, so HTTP does not encrypt it again.
func http2Only() *http.Protocols {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	return protocols
}

// signsOfLife ends a connection whose other side does not answer anymore.
func signsOfLife() *http.HTTP2Config {
	return &http.HTTP2Config{SendPingTimeout: silence, PingTimeout: patience}
}

// watchedConn is a connection that tells when it ends, why, and when the other
// side last sent something. HTTP keeps all of it to itself.
type watchedConn struct {
	net.Conn
	closed chan struct{}
	close  func() error

	mu   sync.Mutex
	err  error     // why reading failed first
	read time.Time // when something was last read, or when the connection began
}

func watch(conn net.Conn) *watchedConn {
	w := &watchedConn{Conn: conn, closed: make(chan struct{}), read: time.Now()}
	w.close = sync.OnceValue(func() error {
		defer close(w.closed)
		return conn.Close()
	})
	return w
}

func (w *watchedConn) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	// An agent that ends sends the end of the connection.
	if n > 0 || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		w.read = time.Now()
	}
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

func (w *watchedConn) lastRead() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.read
}

// Close ends the connection from this side. HTTP does it when reading failed, or
// when it got no sign of life.
func (w *watchedConn) Close() error {
	w.mu.Lock()
	if w.err == nil {
		w.err = errSilent
	}
	w.mu.Unlock()
	return w.close()
}

func (w *watchedConn) reason() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if errors.Is(w.err, io.EOF) {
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
