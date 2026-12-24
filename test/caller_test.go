package test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// How long the server waits for others.
const (
	requestLimit = 10 * time.Second // for a request to arrive as a whole
	answerLimit  = 30 * time.Second // for a caller to take the answer
)

// visit opens a connection to a server, as anyone can, and sends exactly this
// text over it.
func (s *server) visit(text string) *tls.Conn {
	s.t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: patience}, "tcp", s.address, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { conn.Close() })
	if err := conn.SetWriteDeadline(time.Now().Add(patience)); err != nil {
		s.t.Fatal(err)
	}
	if _, err := io.WriteString(conn, text); err != nil {
		s.t.Fatal(err)
	}
	return conn
}

func TestServerGivesUpOnARequestThatStopsHalfway(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s := newComputer(t).startServer()
	authorization := "Authorization: Bearer " + s.token() + "\r\n"
	const (
		create = "POST /api/v1/access-tokens HTTP/1.1\r\nHost: nori\r\nContent-Type: application/json\r\nContent-Length: 100\r\n"
		list   = "GET /api/v1/access-tokens HTTP/1.1\r\nHost: nori\r\nContent-Length: 100\r\n"
	)
	callers := map[string]net.Conn{
		"in its header":                     s.visit(create),
		"without an access token":           s.visit(create + "\r\n{"),
		"with an access token":              s.visit(create + authorization + "\r\n{"),
		"with a body that nobody asked for": s.visit(list + authorization + "\r\n{"),
	}
	giveUp := time.Now().Add(requestLimit + patience)
	for name, conn := range callers { //nolint:paralleltest // they wait at the same time already
		t.Run(name, func(t *testing.T) {
			if err := conn.SetReadDeadline(giveUp); err != nil {
				t.Fatal(err)
			}
			// However the connection ends, it is not this side that gives up.
			if answered, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the server still waits for the rest, and answered %q", answered)
			}
		})
	}
}

// sideOf returns the file that the server has for its side of a connection.
func (s *server) sideOf(conn net.Conn) string {
	s.t.Helper()
	for _, side := range s.ownSockets(connected, "tcp", "tcp6") {
		if side.peer == conn.LocalAddr().String() {
			return side.file()
		}
	}
	s.t.Fatalf("the server does not have the connection of %s", conn.LocalAddr())
	return ""
}

// askWithoutReading asks the server for more than the kernel keeps for a caller
// that does not read, over a connection that it returns.
func (s *server) askWithoutReading() net.Conn {
	s.t.Helper()
	const request = "GET /api/openapi.json HTTP/1.1\r\nHost: nori\r\nAuthorization: Bearer %s\r\n\r\n"
	return s.visit(strings.Repeat(fmt.Sprintf(request, s.token()), 1000))
}

func newHTTP2Transport() *http.Transport {
	transport := &http.Transport{Protocols: new(http.Protocols), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	transport.Protocols.SetHTTP2(true)
	return transport
}

func TestServerGivesUpOnARequestThatStopsHalfwayInHTTP2(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	ctx, cancel := context.WithTimeout(t.Context(), requestLimit+patience)
	defer cancel()
	body, rest := io.Pipe()
	defer rest.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+s.address+"/api/v1/access-tokens", body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token())
	transport := newHTTP2Transport()
	defer transport.CloseIdleConnections()

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("the server still waits for the rest: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestTimeout {
		t.Errorf("the server answered %s", response.Status)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "request-timeout"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

// deafConn is a connection where no new Read returns once it is deaf, until the
// test ends.
type deafConn struct {
	net.Conn
	deaf, ended chan struct{}
}

func (c *deafConn) Read(p []byte) (int, error) {
	select {
	case <-c.deaf:
		<-c.ended
		return 0, net.ErrClosed
	default:
		return c.Conn.Read(p)
	}
}

// askWithoutReadingInHTTP2 does what askWithoutReading does, with the requests
// at the same time instead of one after the other.
func (s *server) askWithoutReadingInHTTP2() net.Conn {
	s.t.Helper()
	conn, err := net.DialTimeout("tcp", s.address, patience)
	if err != nil {
		s.t.Fatal(err)
	}
	caller := &deafConn{Conn: conn, deaf: make(chan struct{}), ended: make(chan struct{})}
	transport := newHTTP2Transport()
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) { return caller, nil }
	ask := func() error {
		request, err := http.NewRequestWithContext(s.t.Context(), http.MethodGet, "https://"+s.address+"/api/openapi.json", http.NoBody)
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer "+s.token())
		response, err := transport.RoundTrip(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, err = io.Copy(io.Discard, response.Body)
		return err
	}
	if err := ask(); err != nil { // tells how many requests the server takes at the same time
		s.t.Fatal(err)
	}
	close(caller.deaf)
	var asking sync.WaitGroup
	for range 250 {
		asking.Go(func() { ask() }) //nolint:errcheck // it never gets the answer
	}
	s.t.Cleanup(func() { close(caller.ended); conn.Close(); asking.Wait() })
	return caller
}

func TestServerGivesUpOnlyOnCallersThatDoNotReadTheAnswer(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.hasContainers(podmanContainer{"site", "nginx", "running", time.Hour})
	agent := m.join(admin, "web") // before the callers, so that it is connected for longer
	// A caller that does not read cannot notice how its connection ends.
	callers := map[string]string{"HTTP/1.1": s.sideOf(s.askWithoutReading()), "HTTP/2": s.sideOf(s.askWithoutReadingInHTTP2())}

	for protocol, side := range callers { //nolint:paralleltest // they wait at the same time already
		t.Run(protocol, func(t *testing.T) {
			// Before the server closes, TLS tries for 5 more seconds to say so.
			waitAtMost(t, answerLimit+2*patience, "the server gives up on the caller", func() bool { return !s.files()[side] })
		})
	}
	t.Run("and not on an agent", func(t *testing.T) {
		r := admin.in(t).nori("", "container", "list")
		checkLines(t, r.stdout, `^MACHINE `, `^web +site `)
		if log := agent.stderr.String(); log != "" {
			t.Errorf("the agent had a problem meanwhile: %s", log)
		}
	})
}

func TestServerWaitsForASlowRequestUntilTheLimit(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	got := newTool(t, s).postWhile("/api/v1/access-tokens", "Bearer "+s.token(), `{"name":"slow","permission":"read","scope":{"kind":"installation"}}`, func() {
		// Nothing shows that the server still waits. This only gives it the time to
		// give up too early.
		time.Sleep(requestLimit * 7 / 10)
	})
	if want := "201 Created"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
}
