package access

import (
	"context"

	"github.com/enzopita/nori/internal/store"
)

// UnfinishedOperations returns every operation that did not end, the oldest first,
// for the server to go on with. Nobody asks for it, so nothing is checked.
func (c *Control) UnfinishedOperations(ctx context.Context) ([]store.Operation, error) {
	return c.store.UnfinishedOperations(ctx)
}

// ChangeOperation changes an operation that did not end, for the module that
// carries it out. The server does that on its own: what the access token allows was
// checked when the operation was accepted, and it goes on even if the access token
// is revoked. It returns store.ErrNotFound if the operation ended.
func (c *Control) ChangeOperation(ctx context.Context, id string, change func(*store.OperationChange) error) error {
	return c.store.ChangeOperation(ctx, id, change)
}
