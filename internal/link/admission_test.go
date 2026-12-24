package link_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/link"
)

// decisionTime is how long the server has to accept or refuse an agent.
const decisionTime = 30 * time.Second

// served is an agent that answers a server, on a clock that only the test moves.
type served struct {
	server   *link.Agent // the side of the server
	conn     net.Conn    // the same, for what no server of nori does
	began    time.Time
	accepted []time.Duration // when the agent heard that the server accepts it, since it began
	ended    chan error
	stop     context.CancelFunc
	number   int64
	describe func() // runs before the agent describes its machine
}

// serves starts an agent that answers a server.
func serves(t *testing.T) *served {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	server, agent := net.Pipe()
	s := &served{conn: server, began: time.Now(), ended: make(chan error, 1), stop: stop, describe: func() {}}
	machine := link.Machine{
		Describe: func(context.Context) (api.MachineDescription, error) {
			s.describe()
			return api.MachineDescription{Architecture: "amd64", PodmanVersion: "5.4.2"}, nil
		},
		Number:     func() (int64, error) { return s.number, nil },
		KeepNumber: func(number int64) error { s.number = number; return nil },
	}
	go func() {
		s.ended <- link.Serve(ctx, agent, machine, func() error {
			s.accepted = append(s.accepted, time.Since(s.began))
			return nil
		})
	}()
	return s
}

// opens is serves with the server of nori on the other side.
func opens(t *testing.T) *served {
	t.Helper()
	return servesOver(t, func(server net.Conn) net.Conn { return server })
}

// servesOver is opens with a change to the connection of the server.
func servesOver(t *testing.T, change func(net.Conn) net.Conn) *served {
	t.Helper()
	s := serves(t)
	server, err := link.Open(t.Context(), change(s.conn))
	if err != nil {
		t.Fatal(err)
	}
	s.server = server
	t.Cleanup(func() { s.stop(); server.Close(); synctest.Wait() })
	return s
}

// end waits until the agent does not answer anymore, and returns why and when.
func (s *served) end() (after time.Duration, why error) {
	why = <-s.ended
	return time.Since(s.began).Truncate(time.Second), why
}

func (s *served) checkUndecidedAt(t *testing.T, want time.Duration) {
	t.Helper()
	after, why := s.end()
	if !errors.Is(why, link.ErrUndecided) {
		t.Errorf("the connection ended with %v, want %v", why, link.ErrUndecided)
	}
	if after != want {
		t.Errorf("the connection ended after %v, want %v", after, want)
	}
	if len(s.accepted) != 0 {
		t.Errorf("the agent heard after %v that the server accepts it", s.accepted)
	}
}

func TestServerHasALimitToDecideAboutAnAgent(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]func(*testing.T, *served){
		"that only answers the signs of life": func(*testing.T, *served) {},
		"that asks for signs of life": func(t *testing.T, s *served) {
			t.Helper()
			for range 5 {
				time.Sleep(5 * time.Second)
				if !s.server.GivesSignOfLife(t.Context()) {
					t.Error("the agent gave no sign of life")
				}
			}
		},
		"that changes the number again and again": func(t *testing.T, s *served) {
			t.Helper()
			for number := range int64(5) {
				time.Sleep(5 * time.Second)
				if err := s.server.KeepNumber(t.Context(), number+1); err != nil {
					t.Error(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := opens(t)
				meanwhile(t, s)
				s.checkUndecidedAt(t, decisionTime)
			})
		})
	}
}

func TestLimitToDecideSaysHowLongItIs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, why := opens(t).end()
		if why == nil {
			t.Fatal("the connection ended without saying why")
		}
		if want := "the server did not accept or refuse the agent within 30s"; why.Error() != want {
			t.Errorf("the connection ended with %q, want %q", why, want)
		}
	})
}

// The agent cannot know what a request says before it arrived.
func TestRefusalThatDoesNotArriveAsAWholeExtendsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := serves(t)
		ctx, cancel := context.WithCancel(t.Context())
		transport := &http.Transport{
			Protocols:   new(http.Protocols),
			DialContext: func(context.Context, string, string) (net.Conn, error) { return s.conn, nil },
		}
		transport.Protocols.SetUnencryptedHTTP2(true)
		body, sends := net.Pipe()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent/v1/refusal", body)
		if err != nil {
			t.Fatal(err)
		}
		asked := make(chan struct{})
		go func() {
			defer close(asked)
			if response, err := transport.RoundTrip(request); err == nil {
				response.Body.Close()
			}
		}()
		if _, err := sends.Write([]byte(`{"reason":`)); err != nil {
			t.Fatal(err)
		}

		s.checkUndecidedAt(t, decisionTime)
		cancel()
		sends.Close()
		<-asked
		s.stop()
	})
}

func TestAcceptedConnectionOutlivesTheLimitToDecide(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]time.Duration{
		"accepted at once": 0, "accepted right before the limit": decisionTime - time.Millisecond,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := opens(t)
				time.Sleep(after)
				if _, err := s.server.Describe(t.Context()); err != nil {
					t.Fatal(err)
				}
				if want := []time.Duration{after}; !slices.Equal(s.accepted, want) {
					t.Errorf("the agent heard after %v that the server accepts it, want %v", s.accepted, want)
				}

				time.Sleep(24 * time.Hour) // without a call
				select {
				case why := <-s.ended:
					t.Fatalf("the connection ended with %v", why)
				default:
				}
				if _, err := s.server.Describe(t.Context()); err != nil {
					t.Errorf("after a day, the agent does not answer: %v", err)
				}
				if len(s.accepted) != 1 {
					t.Errorf("the agent heard %d times that the server accepts it, want 1", len(s.accepted))
				}

				s.server.Close()
				_, ended := s.end()
				if !errors.Is(ended, link.ErrDisconnected) {
					t.Errorf("the connection ended with %v, want %v", ended, link.ErrDisconnected)
				}
				if errors.Is(ended, link.ErrUndecided) {
					t.Errorf("the connection ended with %v, although the server had decided", ended)
				}
			})
		})
	}
}

// The machine takes its time to describe itself, and meanwhile the connection ends.
func TestAgentIsNotAcceptedAfterItsConnectionEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ends func(*served)
		want time.Duration
	}{
		"because of the limit":           {func(*served) {}, decisionTime},
		"because the server hung up":     {func(s *served) { s.server.Close() }, decisionTime - time.Second},
		"because the agent had to leave": {func(s *served) { s.stop() }, decisionTime - time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := opens(t)
				s.describe = func() { time.Sleep(5 * time.Second) }
				time.Sleep(decisionTime - time.Second)
				asked := make(chan struct{})
				go func() {
					defer close(asked)
					s.server.Describe(t.Context()) //nolint:errcheck // the connection ends before the answer
				}()
				synctest.Wait()

				test.ends(s)
				if after, _ := s.end(); after != test.want { //nolint:errcheck // each one ends it for another reason
					t.Errorf("the connection ended after %v, want %v", after, test.want)
				}
				time.Sleep(time.Minute) // the machine describes itself meanwhile
				<-asked
				if len(s.accepted) != 0 {
					t.Errorf("the agent heard after %v that the server accepts it", s.accepted)
				}
			})
		})
	}
}

func TestRefusalWinsOverTheLimitToDecide(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]time.Duration{
		"long before it": time.Second, "right before it": decisionTime - time.Nanosecond, "at the same moment": decisionTime,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := opens(t)
				time.Sleep(after)
				s.server.Refuse(t.Context(), link.ErrOldNumber) //nolint:errcheck // the agent can hang up before it answers
				if _, why := s.end(); !errors.Is(why, link.ErrOldNumber) {
					t.Errorf("the connection ended with %v, want %v", why, link.ErrOldNumber)
				}
			})
		})
	}
}

// hangsUpAfter is a connection that ends as soon as a text was sent over it.
type hangsUpAfter struct {
	net.Conn
	text string
}

func (h hangsUpAfter) Write(p []byte) (int, error) {
	n, err := h.Conn.Write(p)
	if bytes.Contains(p, []byte(h.text)) {
		return n, errors.Join(err, h.Close())
	}
	return n, err
}

// The server gives up on an agent that is slow to hear a refusal, and hangs up.
func TestRefusalWinsOverTheEndOfTheConnection(t *testing.T) {
	t.Parallel()
	for name, accepted := range map[string]bool{"before the server decided": false, "after it accepted the agent": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 200 { // which of the two the agent notices first is up to chance
				synctest.Test(t, func(t *testing.T) {
					s := servesOver(t, func(server net.Conn) net.Conn { return hangsUpAfter{server, "old-number"} })
					if accepted {
						if _, err := s.server.Describe(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					s.server.Refuse(t.Context(), link.ErrOldNumber) //nolint:errcheck // nobody waits for the answer
					if _, why := s.end(); !errors.Is(why, link.ErrOldNumber) {
						t.Fatalf("the connection ended with %v, want %v", why, link.ErrOldNumber)
					}
				})
			}
		})
	}
}

func TestConnectionThatEndsBeforeADecisionIsUndecided(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := opens(t)
		time.Sleep(3 * time.Second)
		s.server.Close()
		after, why := s.end()
		if !errors.Is(why, link.ErrUndecided) {
			t.Errorf("the connection ended with %v, want %v", why, link.ErrUndecided)
		}
		if !strings.Contains(why.Error(), "the connection ended") {
			t.Errorf("the connection ended with %q, want it to say that it was not the limit", why)
		}
		if after != 3*time.Second {
			t.Errorf("the connection ended after %v, want 3s", after)
		}
	})
}

func TestAgentThatHasToStopDoesNotWaitForADecision(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := opens(t)
		time.Sleep(10 * time.Second)
		s.stop()
		after, why := s.end()
		if why != nil {
			t.Errorf("the connection ended with %v, want no error", why)
		}
		if after != 10*time.Second {
			t.Errorf("the connection ended after %v, want 10s", after)
		}
	})
}
