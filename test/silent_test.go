package test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/test/silent"
)

// saysNoDecision is what the agent writes when the server neither accepts nor refuses it.
const saysNoDecision = "cannot connect: the server did not accept or refuse the agent within 10s"

// getsStuck puts a server that is stuck in the place of the one of the test: it has the
// same identity and address, and does with each agent only what do says. Stop ends it.
func (i *interruption) getsStuck(do func(context.Context, *link.Agent)) (stop func()) {
	i.t.Helper()
	i.server.stop()
	end, err := silent.Serve(context.Background(), i.data, i.server.address, do)
	if err != nil {
		i.t.Fatal(err)
	}
	stopped := false
	stop = func() {
		i.t.Helper()
		if stopped {
			return
		}
		stopped = true
		if err := end(); err != nil {
			i.t.Error(err)
		}
	}
	i.t.Cleanup(stop)
	return stop
}

func TestAgentGivesUpOnAServerThatDoesNotDecide(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	var connections atomic.Int32
	stop := i.getsStuck(func(ctx context.Context, agent *link.Agent) {
		connections.Add(1)
		silent.Wait(ctx, agent)
	})
	waitUntil(t, "the agent connects", func() bool { return connections.Load() == 1 })

	waitAtMost(t, admissionLimit+patience, "the agent gives up", func() bool { return i.agent.said(saysNoDecision) })
	waitUntil(t, "the agent connects again", func() bool { return connections.Load() == 2 })
	stop()
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.waitLongerForMachine(admissionLimit+patience, "web", true)
}
