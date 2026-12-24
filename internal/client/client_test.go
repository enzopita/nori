package client_test

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// clientOf returns a client of a server that answers as handler does.
func clientOf(t *testing.T, handler http.Handler) *client.Client {
	t.Helper()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	authority, err := trust.OpenAuthority(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	config, err := authority.ServerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Listener = tls.NewListener(server.Listener, config) // StartTLS would add a certificate of its own
	server.Start()
	t.Cleanup(server.Close)
	c, err := client.New(server.Listener.Addr().String(), trust.NewCredential(authority.Fingerprint()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Only the server that created the access token can redirect its holder, and
// the real one never does, so no command can show this from the outside.
func TestClientDoesNotFollowItsServerToAnotherOne(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		fmt.Fprint(w, `{"user":"impostor","permission":"admin"}`)
	}))
	t.Cleanup(other.Close)
	c := clientOf(t, http.RedirectHandler(other.URL, http.StatusFound))
	identity, err := c.WhoAmI(t.Context())
	if err == nil {
		t.Errorf("the client took the answer of another server: %+v", identity)
	}
	if called.Load() {
		t.Error("the client called another server")
	}
}

// Nori itself always reads the number first, so no command can show this.
func TestClientAsksNothingAboutARevisionThatCannotBe(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]func(t *testing.T, c *client.Client) error{
		"to show it": func(t *testing.T, c *client.Client) error {
			t.Helper()
			_, err := c.Revision(t.Context(), "blog", "web", 0)
			return err
		},
		"to compare it": func(t *testing.T, c *client.Client) error {
			t.Helper()
			_, err := c.CompareRevisions(t.Context(), "blog", "web", 1, -1)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Bool
			c := clientOf(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Store(true) }))
			err := ask(t, c)
			if asked.Load() {
				t.Error("the client asked the server")
			}
			refused, ok := errors.AsType[*api.Error](err)
			if !ok {
				t.Fatalf("the client returned %v, want why it cannot be", err)
			}
			if len(refused.Errors) != 1 {
				t.Fatalf("the client refused %+v, want one field", refused.Errors)
			}
			if got, want := refused.Errors[0].Location, "path.revision"; got != want {
				t.Errorf("the client refused %s, want %s", got, want)
			}
		})
	}
}
