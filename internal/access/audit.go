package access

import (
	"context"

	"github.com/enzopita/nori/internal/store"
)

// Actions, as the audit log names them.
const (
	actionAuthenticate  = "authenticate"
	actionCreateToken   = "create-access-token"
	actionRevokeToken   = "revoke-access-token"
	actionListTokens    = "list-access-tokens"
	actionListAuditLog  = "list-audit-log"
	actionAddMachine    = "add-machine"
	actionJoinMachine   = "join-machine"
	actionRemoveMachine = "remove-machine"

	actionListenOnPublicAddress = "listen-on-public-address"
)

// Results of an action, as the audit log names them.
const (
	resultSuccess = "success"
	resultDenied  = "denied"
)

// AuditEntry says who did what, and when. Nori offers no way to edit or delete
// it.
type AuditEntry = store.AuditEntry

// RecordPublicAddress records in the audit log that the server listens on an
// address that the internet may reach. Nori allows it, but recommends against
// it (ADR 0005).
func (c *Control) RecordPublicAddress(ctx context.Context, address string) error {
	return c.store.AddAuditEntry(ctx, nobody.entry(actionListenOnPublicAddress, address, resultSuccess))
}

// AuditLog returns the newest entries of the audit log, oldest first.
func (c *Control) AuditLog(ctx context.Context, by Identity, limit int) ([]AuditEntry, error) {
	if err := c.requireAdmin(ctx, by, actionListAuditLog, ""); err != nil {
		return nil, err
	}
	return c.store.AuditLog(ctx, limit)
}
