package test

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// joinHostileMachine joins a machine that someone else controls, and connects an
// agent that gives these answers to what the server asks, by path. The agent of
// nori never gives such answers, so this is the one test that knows how a server
// and an agent talk.
func (c *computer) joinHostileMachine(s *server, name string, answers map[string]string) {
	c.t.Helper()
	key, body := joinRequest(c.t, func(r map[string]any) { r["name"] = name })
	response := newTool(c.t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+c.addMachine().JoinToken, body)
	var joined struct {
		Certificate []byte `json:"certificate"`
	}
	if err := json.NewDecoder(response.Body).Decode(&joined); err != nil {
		c.t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", s.address, &tls.Config{
		InsecureSkipVerify: true, NextProtos: []string{"nori-agent"},
		Certificates: []tls.Certificate{{Certificate: [][]byte{joined.Certificate}, PrivateKey: key}},
	})
	if err != nil {
		c.t.Fatal(err)
	}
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
	c.t.Cleanup(func() { agent.Close(); <-served })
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

// honestDescription is what the agent of an ordinary machine says of it.
const honestDescription = `{"architecture":"amd64","podman_version":"5.4.2"}`

func TestHostileMachineDoesNotHideTheContainersOfOthers(t *testing.T) {
	t.Parallel()
	for name, createdAt := range map[string]string{
		"with a time zone that does not exist": "2026-01-01T00:00:00+24:00",
		"with a time that is not one":          "yesterday",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			web.hasContainers(podmanContainer{"site", "nginx", "running", 2 * time.Hour})
			web.join(admin, "web")
			admin.joinHostileMachine(s, "db", map[string]string{
				"/v1/machine":    honestDescription,
				"/v1/containers": `[{"name":"site","image":"nginx","state":"running","created_at":"` + createdAt + `"}]`,
			})
			admin.waitForMachine("db", true)

			r := admin.nori("", "container", "list")
			if r.exitCode != 0 {
				t.Errorf("container list exited with %d", r.exitCode)
			}
			checkLines(t, r.stdout, `^MACHINE `, `^web +site +nginx +running +2h +unmanaged$`)
			if want := "missing the containers of db"; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
		})
	}
}

func TestHostileMachineDoesNotFillTheLog(t *testing.T) {
	t.Parallel()
	const container = `[{"name":"site","image":"nginx","state":"running","created_at":"2026-01-01T00:00:00Z"}]`
	long := strings.Repeat("n", 1_000_000)
	for name, test := range map[string]struct{ description, containers, reason string }{
		"with the name of a container": {
			honestDescription, strings.Replace(container, "site", long, 1), "cannot be the name of a container",
		},
		"with the time of a container": {
			honestDescription, strings.Replace(container, "2026-01-01T00:00:00Z", long, 1), "parsing time",
		},
		"with its architecture": {
			strings.Replace(honestDescription, "amd64", long, 1), container, "is not an architecture",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.joinHostileMachine(s, "db", map[string]string{"/v1/machine": test.description, "/v1/containers": test.containers})
			waitUntil(t, "the log says why the machine was refused", func() bool {
				admin.containers()
				return strings.Contains(s.stderr.String(), test.reason)
			})

			line, _, _ := strings.Cut(s.stderr.String(), "\n")
			if len(line) > 2000 {
				t.Errorf("a line of the log has %d characters, and starts with %s", len(line), line[:200])
			}
		})
	}
}
