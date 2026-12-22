// Package hostile is an agent on a machine that someone else controls. It says
// what the agent of nori never does, so this is the one place among the tests
// that knows how a server and an agent talk.
package hostile

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
)

// What a server asks an agent, by path.
const (
	Machine    = "/v1/machine"
	Containers = "/v1/containers"
)

// HonestMachine is what the agent of an ordinary machine says of it.
const HonestMachine = `{"architecture":"amd64","podman_version":"5.4.2"}`

// Connect gives these answers to the server on the other side of a connection,
// by path, as the machine that has the certificate. It does so until the caller
// calls stop, which closes the connection.
func Connect(server net.Conn, certificate tls.Certificate, answers map[string]string) (stop func()) {
	conn := tls.Client(server, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"nori-agent"},
		Certificates:       []tls.Certificate{certificate},
	})
	agent := &http.Server{
		Protocols: new(http.Protocols),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, answers[r.URL.Path]) //nolint:errcheck // it fails when the server hangs up on the agent
		}),
	}
	agent.Protocols.SetUnencryptedHTTP2(true) // the connection is encrypted already
	served := make(chan struct{})
	go func() {
		defer close(served)
		agent.Serve(&onlyConnection{Conn: conn, ended: make(chan struct{})}) //nolint:errcheck // it ends with the test
	}()
	return func() {
		agent.Close()
		<-served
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
