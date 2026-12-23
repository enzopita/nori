package access

import (
	"context"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// UnfinishedOperations returns every operation that did not end, the oldest first,
// for the server to go on with. Nobody asks for it, so nothing is checked.
func (c *Control) UnfinishedOperations(ctx context.Context) ([]store.Operation, error) {
	return c.store.UnfinishedOperations(ctx)
}

// UnfinishedOperationsOf returns every operation of a machine that did not end, the
// oldest first.
func (c *Control) UnfinishedOperationsOf(ctx context.Context, machine trust.Fingerprint) ([]store.Operation, error) {
	return c.store.UnfinishedOperationsOf(ctx, machine)
}

// UnfinishedOperation returns the operation with an ID. It returns store.ErrNotFound if it
// ended.
func (c *Control) UnfinishedOperation(ctx context.Context, id string) (store.Operation, error) {
	return c.store.UnfinishedOperation(ctx, id)
}

// Mark returns a text that only this server makes of a content, as store.Store.Mark does.
func (c *Control) Mark(content []byte) []byte { return c.store.Mark(content) }

// UnitOf returns how the unit of an app was left, as store.Store.UnitOf does.
func (c *Control) UnitOf(a store.App) (app.Unit, error) { return c.store.UnitOf(a) }

// ChangeOperation changes an operation that did not end, for the module that
// carries it out. The server does that on its own: what the access token allows was
// checked when the operation was accepted, and it goes on even if the access token
// is revoked. It returns store.ErrNotFound if the operation ended.
func (c *Control) ChangeOperation(ctx context.Context, id string, change func(*store.OperationChange) error) error {
	return c.store.ChangeOperation(ctx, id, change)
}
