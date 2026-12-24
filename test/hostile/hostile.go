// Package hostile is an agent on a machine that someone else controls. It says
// what the agent of nori never does, so this is the one place among the tests
// that knows how a server and an agent talk.
package hostile

import (
	"cmp"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// What a server asks an agent, by path.
const (
	Description = "/v1/machine"
	Containers  = "/v1/containers"
	Apps        = "/v1/apps"
	Ports       = "/v1/ports"
	Logs        = "/logs" // of any app: only the end of the path

	number     = "/v1/number"
	kept       = "/v1/operations"
	operations = kept + "/"
	permission = "/permission"
	following  = "/logs/new"
)

// HonestMachine is what the agent of an ordinary machine says of it.
const HonestMachine = `{"architecture":"amd64","podman_version":"5.4.2"}`

// HangsUp is when an agent hangs up on the server that gives it a number.
type HangsUp int

// When an agent hangs up.
const (
	Never HangsUp = iota
	BeforeItKeepsTheNumber
	BeforeItSaysThatItKeptTheNumber
)

// Machine is a machine that someone else controls.
type Machine struct {
	Certificate tls.Certificate
	Answers     map[string]string // to what the server asks, by path
	// Kept are the operations that the machine says it has, or empty for none.
	Kept string
	// Progress is what the machine says of every operation. It accepts them all, unless
	// this is empty.
	Progress string
	// Asked runs before the machine answers what the server asks of an operation, unless
	// it is nil. The path ends with the ID of the operation, or has what follows it.
	Asked func(method, path string)
	// Allowed gets what the server sends each time that it lets the machine begin an
	// operation, unless it is nil.
	Allowed func(confidential string)
	// WritesLog writes what the machine says while the server follows a log, until it
	// returns. It is nil for a machine whose apps write nothing.
	WritesLog func(server io.Writer)
	HangsUp   HangsUp
	Delay     func() // runs before the machine keeps a number, unless it is nil
	Hesitate  func() // runs before the machine accepts an order, unless it is nil
	// LastConnection is what the machine keeps of its last connection, as the file
	// of an agent has it, or empty before the first one.
	LastConnection string
}

// Connect poses as the agent of the machine to the server on the other side of a
// connection. It does so until the caller calls stop, which closes the connection.
func (m *Machine) Connect(server net.Conn) (stop func()) {
	conn := tls.Client(server, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"nori-agent"},
		Certificates:       []tls.Certificate{m.Certificate},
	})
	var answering sync.Mutex // Close does not wait for the answers
	agent := &http.Server{Protocols: new(http.Protocols)}
	agent.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, following) { // the others do not wait for its end
			m.answer(w, r, agent)
			return
		}
		answering.Lock()
		defer answering.Unlock()
		m.answer(w, r, agent)
	})
	agent.Protocols.SetUnencryptedHTTP2(true) // the connection is encrypted already
	served := make(chan struct{})
	go func() {
		defer close(served)
		agent.Serve(&onlyConnection{Conn: conn, ended: make(chan struct{})}) //nolint:errcheck // it ends with the test
	}()
	return func() {
		agent.Close()
		<-served
		answering.Lock()
		defer answering.Unlock()
	}
}

func (m *Machine) answer(w http.ResponseWriter, r *http.Request, agent *http.Server) {
	if m.Asked != nil && strings.HasPrefix(r.URL.Path, operations) {
		m.Asked(r.Method, strings.TrimPrefix(r.URL.Path, operations))
	}
	if m.Allowed != nil && strings.HasPrefix(r.URL.Path, operations) && strings.HasSuffix(r.URL.Path, permission) {
		confidential, err := io.ReadAll(r.Body)
		if err != nil {
			return // the server hung up
		}
		m.Allowed(string(confidential))
	}
	switch {
	case r.URL.Path == number && r.Method == http.MethodGet:
		io.WriteString(w, cmp.Or(m.LastConnection, "{}")) //nolint:errcheck // it fails when the server hangs up on the agent
	case r.URL.Path == number:
		if m.Delay != nil {
			m.Delay()
		}
		if m.HangsUp == BeforeItKeepsTheNumber {
			agent.Close()
			return
		}
		given, err := io.ReadAll(r.Body)
		if err != nil {
			return // the server hung up
		}
		m.LastConnection = string(given)
		if m.HangsUp == BeforeItSaysThatItKeptTheNumber {
			agent.Close()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == kept:
		io.WriteString(w, cmp.Or(m.Kept, "{}")) //nolint:errcheck // as above
	case strings.HasPrefix(r.URL.Path, operations) && r.Method == http.MethodGet:
		io.WriteString(w, m.Progress) //nolint:errcheck // as above
	case strings.HasPrefix(r.URL.Path, operations) && m.Progress != "":
		if m.Hesitate != nil {
			m.Hesitate()
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(r.URL.Path, following):
		http.NewResponseController(w).Flush() //nolint:errcheck // as above
		if m.WritesLog != nil {
			m.WritesLog(w)
			http.NewResponseController(w).Flush() //nolint:errcheck // as above
		}
		<-r.Context().Done()
	case strings.HasSuffix(r.URL.Path, Logs):
		io.WriteString(w, m.Answers[Logs]) //nolint:errcheck // as above
	default:
		io.WriteString(w, m.Answers[r.URL.Path]) //nolint:errcheck // as above
	}
}

// onlyConnection gives a connection that is open already to an http.Server,
// which takes them only from a listener.
type onlyConnection struct {
	net.Conn
	given bool
	ended chan struct{}
}

func (l *onlyConnection) Accept() (net.Conn, error) {
	if l.given {
		<-l.ended
		return nil, net.ErrClosed
	}
	l.given = true
	return struct{ net.Conn }{l.Conn}, nil // http.Server would speak HTTP/1 to a tls.Conn
}

func (l *onlyConnection) Close() error {
	close(l.ended)
	return nil
}

func (l *onlyConnection) Addr() net.Addr { return l.LocalAddr() }
