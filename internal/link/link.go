// Package link lets a server call its agents. An agent opens the connection and
// keeps it open, and then answers the calls that the server makes over it, so
// that no machine needs an open port. No other package knows which calls there are and how
// they go over the connection. What they say about apps has its JSON format in the types of
// the package app, and what they say about the machine and its containers in the ones of
// the package api.
package link

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

// What an agent offers. The list is fixed: nothing in it runs a command that the
// server chooses. An operation is the only thing that changes anything on the
// machine, besides the number that the agent keeps.
const (
	describePath   = "/v1/machine"
	containersPath = "/v1/containers"
	appsPath       = "/v1/apps"
	portsPath      = "/v1/ports"
	operationsPath = "/v1/operations"
	numberPath     = "/v1/number"
	lifePath       = "/v1/sign-of-life"
	refusePath     = "/v1/refusal"
)

const (
	// callTimeout is how long an agent has to answer a call. Podman takes less
	// than a second on a small machine that is busy, and a person may be waiting.
	callTimeout = 5 * time.Second
	// maxAnswer is far more than an answer takes, and far less than what would
	// fill the memory of the server.
	maxAnswer = 1 << 20
	// maxOrder is more than an order takes, which has a document. The package json can
	// write one in more bytes than the API received.
	maxOrder = 2 * app.MaxDocument
	// orderTimeout is how long an order has to arrive, which has megabytes if the
	// document does. Nobody waits for it: the operation runs on its own.
	orderTimeout = time.Minute
	// maxUnread is how much of an answer the server keeps in memory until it reads it.
	// The agent waits with the rest. Many people can follow logs at the same time, and
	// some of them slowly.
	maxUnread = 64 << 10
	// refusalTimeout is how long an agent that is refused can take to hear it.
	refusalTimeout = 2 * time.Second
	// silence is how long one side lets the other be silent before it asks for a
	// sign of life, and patience is how long it then waits for it. A network that
	// fails announces nothing, so this is how both notice.
	silence  = 10 * time.Second
	patience = 10 * time.Second
	// refusalGrace is how long an agent whose connection ends still looks for the reason
	// that the server gave, which can arrive together with the end.
	refusalGrace = 100 * time.Millisecond
)

// admissionLimit is how long the server has to accept or refuse an agent, from when the
// connection is open. Nothing but one of the two extends it. The server makes five calls
// before it accepts an agent, each with its callTimeout, and this leaves 5 seconds more.
// The tests build a nori of their own with a shorter one, as the flag -X of the linker
// allows. Nothing changes it in a nori that was built.
var admissionLimit = "30s"

// ErrDisconnected means that a connection ended before anyone asked for it.
var ErrDisconnected = errors.New("the connection ended")

// ErrUndecided means that a connection ended before the server accepted or refused the
// agent. It says nothing about the machine: the server was not there to decide.
var ErrUndecided = errors.New("the server did not accept or refuse the agent")

// ErrRefused means that the server does not know the machine of the agent, or
// that the machine was removed. Only then can the machine join again.
var ErrRefused = errors.New("the server refused this machine")

// ErrNotAccepted means that the server refused an agent of a machine that it
// knows, and that it can accept the agent later. The errors below say why.
var ErrNotAccepted = errors.New("the server refused this agent")

var (
	// ErrAnotherAgent means that an agent with the same certificate is connected,
	// and gave a sign of life.
	ErrAnotherAgent = fmt.Errorf("%w, because another agent of this machine is connected", ErrNotAccepted)
	// ErrOldNumber means that the agent does not show the number that the server
	// gave on the last connection of the machine.
	ErrOldNumber = fmt.Errorf("%w, because it does not have the number of the last connection of this machine", ErrNotAccepted)
	// ErrMissingOperation means that the agent does not have the permission for an
	// operation that the server let it begin.
	ErrMissingOperation = fmt.Errorf("%w, because it has no record, or an old one, of an operation that the server let it begin", ErrNotAccepted)
	// errUnknownReason is for a reason that only a newer server has.
	errUnknownReason = fmt.Errorf("%w, for a reason that only a newer version of Nori knows", ErrNotAccepted)
)

// reasons are the errors that a server can give, as they go over the connection.
var reasons = map[string]error{
	"removed": ErrRefused, "another-agent": ErrAnotherAgent, "old-number": ErrOldNumber, "missing-operation": ErrMissingOperation,
}

type refusal struct {
	Reason string `json:"reason"`
}

// errSilent is why a connection ended if the network failed.
var errSilent = errors.New("the other side stopped answering")

// Machine is what an agent tells the server about its machine.
type Machine struct {
	// The server asks for both again and again, and each reads what the machine
	// has at that moment.
	Describe   func(ctx context.Context) (api.MachineDescription, error)
	Containers func(ctx context.Context) ([]api.ContainerDescription, error)
	// Number returns the number that the server gave on the last connection, or 0
	// before the first one. KeepNumber replaces it, and returns once not even a
	// loss of power brings the one before back. Neither runs after Serve returns.
	Number     func() (int64, error)
	KeepNumber func(number int64) error
	// Kept returns the operations that the server did not close.
	Kept func() (app.Kept, error)
	// Apps are what the agent does to the apps of the machine. None of the calls that
	// change something runs after Serve returns. It is nil for an agent that connects only
	// to find out whether the server accepts it, and then each of the calls fails.
	Apps Apps
}

// connectionNumber tells an agent that has everything of the last connection of
// its machine from a copy that was made before.
type connectionNumber struct {
	Number int64 `json:"number"`
}

// Serve answers the calls of the server over a connection that the agent opened,
// until ctx is done, the connection ends, which is ErrDisconnected, or the server
// refuses the agent, which is ErrRefused or ErrNotAccepted. It calls accepted once,
// when it first answers what the server asks about the machine, because the server
// asks only an agent that it accepts. It gives up if accepted fails.
//
// If the connection ends before the server accepts or refuses the agent, or the server
// does neither within admissionLimit, it returns ErrUndecided, and does not call accepted
// after that. Once the server accepted the agent, the connection has no limit.
func Serve(ctx context.Context, conn net.Conn, machine Machine, accepted func() error) error {
	watched := watch(conn)
	defer watched.Close()
	limit, err := time.ParseDuration(admissionLimit)
	if err != nil {
		return err
	}

	// decide reports whether nothing was decided about the agent before. Only the first
	// of these counts: the server accepts it or refuses it, or the time or the connection ends.
	var decided atomic.Bool
	decide := func() bool { return decided.CompareAndSwap(false, true) }
	defer decide()
	late := make(chan struct{})
	defer time.AfterFunc(limit, func() {
		if decide() {
			close(late)
		}
	}).Stop()
	failed := make(chan error, 1)
	fail := func(err error) {
		select {
		case failed <- err:
		default: // it gives up already
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+refusePath, func(w http.ResponseWriter, r *http.Request) {
		told, err := read[refusal](r.Body)
		if err != nil {
			answerUnclear(w, "the refusal", err)
			return
		}
		why, known := reasons[told.Reason]
		if !known {
			why = errUnknownReason
		}
		fail(why)
		decide()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+lifePath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	connection := new(gate)
	defer connection.close()
	numbers := numbers{machine, connection}
	mux.HandleFunc("GET "+numberPath, numbers.show)
	mux.HandleFunc("PUT "+numberPath, numbers.keep)
	mux.HandleFunc("GET "+describePath, func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, func(ctx context.Context) (api.MachineDescription, error) {
			description, err := machine.Describe(ctx)
			if err != nil {
				return api.MachineDescription{}, err
			}
			if decide() {
				if err := accepted(); err != nil {
					fail(err)
				}
			}
			return description, nil
		})
	})
	mux.HandleFunc("GET "+containersPath, func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, machine.Containers)
	})
	mux.HandleFunc("GET "+operationsPath, func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, func(context.Context) (app.Kept, error) { return machine.Kept() })
	})
	offerApps(mux, machine.Apps, connection)
	s := &http.Server{Handler: mux, Protocols: http2Only(), HTTP2: signsOfLife(), ReadHeaderTimeout: callTimeout}
	defer s.Close()
	go s.Serve(&listener{conn: watched, closed: make(chan struct{})}) //nolint:errcheck // it ends with the connection, which says why

	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	case <-late:
		err = fmt.Errorf("%w within %s", ErrUndecided, admissionLimit)
	case <-watched.closed:
		if err = watched.reason(); decide() {
			err = fmt.Errorf("%w: %w", ErrUndecided, err)
		}
	}
	// A server that refuses the agent also hangs up, and can do it right before the limit.
	select {
	case why := <-failed:
		return why
	case <-time.After(refusalGrace):
		return err
	}
}

// gate lets calls change what the agent keeps, one at a time, until the connection
// ends. A call that is left behind could otherwise change it under the next
// connection.
type gate struct {
	mu     sync.Mutex
	closed bool
}

// pass returns what do returns, or ErrDisconnected once the connection ended.
func (g *gate) pass(do func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return ErrDisconnected // nobody is there to hear it
	}
	return do()
}

// close waits for the call that is being answered, and refuses the ones after it.
func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}

// numbers answers what the server asks about the number of the connection.
type numbers struct {
	machine    Machine
	connection *gate
}

func (n numbers) show(w http.ResponseWriter, r *http.Request) {
	answer(w, r, func(context.Context) (shown connectionNumber, err error) {
		err = n.connection.pass(func() (err error) {
			shown.Number, err = n.machine.Number()
			return err
		})
		return shown, err
	})
}

func (n numbers) keep(w http.ResponseWriter, r *http.Request) {
	given, err := read[connectionNumber](r.Body)
	if err != nil {
		answerUnclear(w, "the number of the connection", err)
		return
	}
	if err := n.connection.pass(func() error { return n.machine.KeepNumber(given.Number) }); err != nil {
		answerFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// answer answers a call with what find returns.
func answer[T any](w http.ResponseWriter, r *http.Request, find func(context.Context) (T, error)) {
	found, err := find(r.Context())
	if err != nil {
		answerFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(found) //nolint:errcheck // it fails when the server hung up, and nobody is there to tell
}

func answerFailure(w http.ResponseWriter, err error) {
	slog.Error("could not answer the server", "error", err)
	http.Error(w, "the agent failed, and its log says why", http.StatusInternalServerError)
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
	settings := signsOfLife()
	settings.MaxReceiveBufferPerStream = maxUnread
	transport := &http.Transport{
		Protocols:   http2Only(),
		HTTP2:       settings,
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

// Refuse tells the agent why the server does not accept it, which is ErrRefused or one
// of the errors that are ErrNotAccepted. It is for the caller to close the agent,
// which can fail to hear it.
func (a *Agent) Refuse(ctx context.Context, why error) error {
	ctx, cancel := context.WithTimeout(ctx, refusalTimeout)
	defer cancel()
	for reason, err := range reasons {
		if errors.Is(why, err) {
			return a.tell(ctx, http.MethodPost, refusePath, refusal{reason})
		}
	}
	return fmt.Errorf("an agent cannot be told this: %w", why)
}

// GivesSignOfLife asks the agent for a sign of life, and reports whether it
// answers in time.
func (a *Agent) GivesSignOfLife(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := a.call(ctx, http.MethodGet, lifePath, http.NoBody)
	return err == nil && response.Body.Close() == nil
}

// Number asks the agent for the number that it got on its last connection, which
// is 0 if it never got one.
func (a *Agent) Number(ctx context.Context) (int64, error) {
	shown, err := ask[connectionNumber](ctx, a, numberPath)
	return shown.Number, err
}

// KeepNumber gives the agent the number to show on its next connection. After an
// error, the agent may have it or not.
func (a *Agent) KeepNumber(ctx context.Context, number int64) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, numberPath, connectionNumber{number})
}

// Describe asks the agent about its machine. The answer is safe to show, even if
// someone else controls the machine.
func (a *Agent) Describe(ctx context.Context) (api.MachineDescription, error) {
	return checked(ask[api.MachineDescription](ctx, a, describePath))
}

// Containers asks the agent for the containers of its machine. The answer is safe
// to show, even if someone else controls the machine.
func (a *Agent) Containers(ctx context.Context) ([]api.ContainerDescription, error) {
	return checkedEach(ask[[]api.ContainerDescription](ctx, a, containersPath))
}

// checked returns what an agent answered if it is safe to keep and to show, or only an error.
func checked[T interface{ Check() error }](answer T, err error) (T, error) {
	if err == nil {
		err = briefly(answer.Check())
	}
	if err != nil {
		var nothing T
		return nothing, err
	}
	return answer, nil
}

// checkedEach does what checked does, for a list.
func checkedEach[T interface{ Check() error }](answers []T, err error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	for _, answer := range answers {
		if err := answer.Check(); err != nil {
			return nil, briefly(err)
		}
	}
	return answers, nil
}

// ask calls an operation of the agent and returns its answer, or only an error.
func ask[T any](ctx context.Context, a *Agent, path string) (T, error) {
	return askWithin[T](ctx, a, callTimeout, path)
}

// askWithin does what ask does, for an answer that can take longer.
func askWithin[T any](ctx context.Context, a *Agent, limit time.Duration, path string) (T, error) {
	return answered[T](ctx, a, limit, http.MethodGet, path, http.NoBody)
}

// askAbout does what ask does, and gives the agent what the question is about.
func askAbout[T any](ctx context.Context, a *Agent, path string, about any) (T, error) {
	content, err := json.Marshal(about)
	if err != nil {
		var nothing T
		return nothing, err
	}
	return answered[T](ctx, a, callTimeout, http.MethodPost, path, bytes.NewReader(content))
}

func answered[T any](ctx context.Context, a *Agent, limit time.Duration, method, path string, body io.Reader) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	response, err := a.call(ctx, method, path, body)
	if err != nil {
		var nothing T
		return nothing, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var nothing T
		return nothing, failed(response)
	}
	return read[T](response.Body)
}

// answeredError means that the agent did not do what the server asked.
type answeredError struct{ status int }

func (e answeredError) Error() string {
	return fmt.Sprintf("the agent answered %d %s", e.status, http.StatusText(e.status))
}

// tell gives something to the agent, and returns once the agent has it.
func (a *Agent) tell(ctx context.Context, method, path string, value any) error {
	content, err := json.Marshal(value)
	if err != nil {
		return err
	}
	response, err := a.call(ctx, method, path, bytes.NewReader(content))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusNoContent {
		err = failed(response)
	}
	return errors.Join(err, briefly(response.Body.Close()))
}

// failed returns what an agent that did not do what it was asked said.
func failed(response *http.Response) error {
	if response.StatusCode == http.StatusNotFound {
		return app.ErrUnknownOperation // every other path that the server asks exists
	}
	return answeredError{response.StatusCode}
}

// errUnreadable takes the place of what the decoder says, which can repeat what the
// other side sent. The log gets this error, and nobody knows what an agent that
// someone else controls sends: it also has the secrets of its apps.
var errUnreadable = errors.New("the other side sent something that this version of Nori cannot read")

// read reads what the other side sent, or returns only an error.
func read[T any](body io.Reader) (T, error) {
	content, err := io.ReadAll(io.LimitReader(body, maxAnswer))
	if err != nil {
		var nothing T
		return nothing, briefly(err)
	}
	return decode[T](content)
}

// decode returns what the other side sent, or only an error, which is safe for the log.
func decode[T any](content []byte) (T, error) {
	var value, nothing T
	if json.Unmarshal(content, &value) != nil {
		return nothing, errUnreadable
	}
	return value, nil
}

// call asks something of the agent. The caller closes the answer.
func (a *Agent) call(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://agent"+path, body)
	if err != nil {
		return nil, err
	}
	response, err := a.http.RoundTrip(request)
	return response, briefly(err)
}

// briefError is an error that an agent can have a part in, for the log. Someone else may
// control its machine, and must not be able to fill the log. The end of the message stays,
// because it says what is wrong with what the agent said.
type briefError struct{ error }

func briefly(err error) error {
	if err == nil {
		return nil
	}
	return briefError{err}
}

func (e briefError) Error() string {
	const most = 500 // characters of the beginning, and of the end
	message := e.error.Error()
	if len(message) <= 2*most {
		return message
	}
	return fmt.Sprintf("%s [characters left out: %d] %s", message[:most], len(message)-2*most, message[len(message)-most:])
}

func (e briefError) Unwrap() error { return e.error }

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
