package client_test

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Only the server that created the access token can redirect its holder, and
// the real one never does, so no command can show this from the outside.
func TestClientDoesNotFollowItsServerToAnotherOne(t *testing.T) {
	t.Parallel()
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

	var called atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		fmt.Fprint(w, `{"user":"impostor","permission":"admin"}`)
	}))
	t.Cleanup(other.Close)
	mine := httptest.NewUnstartedServer(http.RedirectHandler(other.URL, http.StatusFound))
	mine.Listener = tls.NewListener(mine.Listener, config) // StartTLS would add a certificate of its own
	mine.Start()
	t.Cleanup(mine.Close)

	c, err := client.New(mine.Listener.Addr().String(), trust.NewCredential(authority.Fingerprint()))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := c.WhoAmI(t.Context())
	if err == nil {
		t.Errorf("the client took the answer of another server: %+v", identity)
	}
	if called.Load() {
		t.Error("the client called another server")
	}
}
