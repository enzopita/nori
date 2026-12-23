package project

import (
	"context"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// AcceptMachine lets in the agent of a machine that was refused, as
// access.Control.AcceptAgent does. The operations that the agent has no permission for
// end as abandoned, because nobody can find out what happened to them.
func (m *Manager) AcceptMachine(ctx context.Context, by access.Identity, name, refusal string) (access.AcceptedAgent, error) {
	return m.control.AcceptAgent(ctx, by, name, refusal, func(change *store.OperationChange) error {
		return abandon(ctx, change, "the agent of the machine was accepted without a record of the operation")
	})
}

// RemoveMachine removes a machine, as access.Control.RemoveMachine does. Its operations
// end, because the server never hears of them again.
func (m *Manager) RemoveMachine(ctx context.Context, by access.Identity, name string) error {
	return m.control.RemoveMachine(ctx, by, name, func(change *store.OperationChange) error {
		if !change.Operation.Allowed {
			return end(ctx, change, notBegun("the machine was removed before it could begin, and nothing changed"))
		}
		return abandon(ctx, change, "the machine was removed before it said how the operation ended")
	})
}

// abandon ends an operation that the machine was let begin, and that nobody will ever
// know the end of.
func abandon(ctx context.Context, change *store.OperationChange, reason string) error {
	return end(ctx, change, app.Outcome{Result: app.Abandoned, Reason: reason, Applied: true})
}
