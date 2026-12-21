package access

import (
	"context"
	"time"

	"github.com/enzopita/nori/internal/store"
)

// Actions, as the audit log names them.
const (
	actionAuthenticate = "authenticate"
	actionCreateToken  = "create-access-token"
	actionRevokeToken  = "revoke-access-token"
	actionListTokens   = "list-access-tokens"
	actionListAuditLog = "list-audit-log"

	actionListenOnPublicAddress = "listen-on-public-address"
)

// Results of an action, as the audit log names them.
const (
	resultSuccess = "success"
	resultDenied  = "denied"
)

// AuditEntry says who did what, and when. Nori offers no way to edit or delete
// it.
type AuditEntry struct {
	Time            time.Time `json:"time" doc:"When it happened"`
	User            string    `json:"user,omitempty" doc:"Name of the user, unless nobody could be identified"`
	AccessTokenName string    `json:"access_token_name,omitempty" doc:"Name of the access token that was used, if any"`
	Action          string    `json:"action" doc:"What was done, or attempted"`
	Target          string    `json:"target,omitempty" doc:"What the action was about, if anything"`
	Result          string    `json:"result" enum:"success,denied" doc:"Whether it was done, or denied"`
}

// RecordPublicAddress records in the audit log that the server listens on an
// address that the internet may reach. Nori allows it, but recommends against
// it (ADR 0005).
func RecordPublicAddress(ctx context.Context, s *store.Store, address string) error {
	return s.AddAuditEntry(ctx, Identity{}.entry(actionListenOnPublicAddress, address, resultSuccess))
}

// AuditLog returns the newest entries of the audit log, oldest first.
func AuditLog(ctx context.Context, s *store.Store, by Identity, limit int) ([]AuditEntry, error) {
	if err := by.requireAdmin(ctx, s, actionListAuditLog, ""); err != nil {
		return nil, err
	}
	stored, err := s.AuditLog(ctx, limit)
	entries := make([]AuditEntry, 0, len(stored))
	for _, entry := range stored {
		entries = append(entries, AuditEntry(entry))
	}
	return entries, err
}
