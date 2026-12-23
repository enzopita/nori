package access

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/store"
)

// RefusedError is how a module says that it decided not to make a change, so that
// the audit log has it as denied. Whoever asked receives only the reason.
type RefusedError struct{ Reason error }

func (e RefusedError) Error() string { return e.Reason.Error() }

// ChangeAsAdmin makes a change that needs admin permission, for a module that
// decides about something other than access. The function change makes it in the
// store, on behalf of the access token with the id by, and adds entry to the audit
// log in the same transaction.
//
// It returns a DeniedError if the permission is not enough, and ErrUnauthenticated
// if the access token has the permission, and was revoked since it was
// authenticated. It records both in the audit log, and also a RefusedError that
// change returns, of which it returns the reason.
func (c *Control) ChangeAsAdmin(ctx context.Context, by Identity, action, target string, change func(by int64, entry store.AuditEntry) error) error {
	if err := c.requireAdmin(ctx, by, action, target); err != nil {
		return err
	}
	err := change(by.accessTokenID, by.entry(action, target, resultSuccess))
	if errors.Is(err, store.ErrRevoked) {
		return c.deny(ctx, by, action, target, ErrUnauthenticated)
	}
	if refused, ok := errors.AsType[RefusedError](err); ok {
		return c.deny(ctx, by, action, target, refused.Reason)
	}
	return err
}
