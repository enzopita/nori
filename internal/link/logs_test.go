package link_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/link"
)

// silentApps never begin to follow a log.
type silentApps struct{ link.Apps }

func (silentApps) FollowLogs(ctx context.Context, _ app.LogSource, _ app.LogPosition, _ func(app.LogLine) error, _ func() error) error {
	<-ctx.Done()
	return ctx.Err()
}

// opensApps returns an agent with these apps, as the server has it.
func opensApps(t *testing.T, apps link.Apps) *link.Agent {
	t.Helper()
	return opensMachine(t, link.Machine{Apps: apps})
}

// opensMachine returns the agent of a machine, as the server has it.
func opensMachine(t *testing.T, machine link.Machine) *link.Agent {
	t.Helper()
	server, conn := net.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- link.Serve(t.Context(), conn, machine, func() error { return nil }) }()
	agent, err := link.Open(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agent.Close(); <-ended }) //nolint:errcheck // it says that the connection ended
	return agent
}

func TestAgentHasALimitToBeginToFollowALog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		agent, began := opensApps(t, silentApps{}), time.Now()
		_, err := agent.FollowLogs(t.Context(), app.LogSource{App: "abcdefghijkl"}, "")
		if err == nil {
			t.Fatal("following the log did not fail")
		}
		if want := "the agent took too long to begin to follow a log"; err.Error() != want {
			t.Errorf("following the log failed with %q, want %q", err, want)
		}
		if after := time.Since(began); after != 15*time.Second {
			t.Errorf("following the log failed after %v, want 15s", after)
		}
	})
}

func TestCallerWhoLeavesDoesNotMakeTheAgentLate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		agent := opensApps(t, silentApps{})
		ctx, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		if _, err := agent.FollowLogs(ctx, app.LogSource{App: "abcdefghijkl"}, ""); !errors.Is(err, context.Canceled) {
			t.Errorf("following the log failed with %v, want %v", err, context.Canceled)
		}
	})
}
