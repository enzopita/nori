package agent

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/enzopita/nori/internal/link"
)

// connection is what happens to one connection to the server.
type connection struct {
	open     time.Duration // before the server accepts the agent
	accepted time.Duration // after that, or less than 0 if the server does not accept it
}

// waitsAfter returns how long the agent waits after each connection.
func waitsAfter(t *testing.T, connections []connection) []time.Duration {
	t.Helper()
	var waits []time.Duration
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		var ended time.Time
		n := 0
		err := stayConnected(ctx, "server:6674", func(accepted func()) error {
			if n > 0 {
				waits = append(waits, time.Since(ended))
			}
			if n == len(connections) {
				stop()
				return nil
			}
			c := connections[n]
			n++
			defer func() { ended = time.Now() }()
			time.Sleep(c.open)
			if c.accepted < 0 {
				return fmt.Errorf("%w: %w", errAway, link.ErrUndecided)
			}
			accepted()
			time.Sleep(c.accepted)
			return link.ErrDisconnected
		})
		if err != nil {
			t.Errorf("the agent gave up: %v", err)
		}
	})
	return waits
}

const notAccepted = -1

func TestWaitToConnectAgainStartsOverOnlyAfterALongConnection(t *testing.T) {
	t.Parallel()
	const second = time.Second
	undecided := connection{35 * second, notAccepted} // the longest one
	for name, test := range map[string]struct {
		connections []connection
		want        []time.Duration
	}{
		"which the server never decided about": {
			slices.Repeat([]connection{undecided}, 9),
			[]time.Duration{500 * time.Millisecond, second, 2 * second, 4 * second, 8 * second, 16 * second, 30 * second, 30 * second, 30 * second},
		},
		"which it accepted late, and that ended soon": {
			[]connection{undecided, undecided, {29 * second, 30 * second}, undecided},
			[]time.Duration{500 * time.Millisecond, second, 2 * second, 4 * second},
		},
		"which it accepted, and that stayed": {
			[]connection{undecided, undecided, {0, 31 * second}, undecided},
			[]time.Duration{500 * time.Millisecond, second, 500 * time.Millisecond, second},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := waitsAfter(t, test.connections); !slices.Equal(got, test.want) {
				t.Errorf("the agent waited %v, want %v", got, test.want)
			}
		})
	}
}
