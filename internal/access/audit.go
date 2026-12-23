package access

import (
	"context"

	"github.com/enzopita/nori/internal/store"
)

// Actions, as the audit log names them.
const (
	actionAuthenticate   = "authenticate"
	actionCreateToken    = "create-access-token"
	actionRevokeToken    = "revoke-access-token"
	actionListTokens     = "list-access-tokens"
	actionListAuditLog   = "list-audit-log"
	actionAddMachine     = "add-machine"
	actionJoinMachine    = "join-machine"
	actionConnectMachine = "connect-machine"
	actionAcceptMachine  = "accept-machine"

	// These are for the module that decides about projects and what they have.
	ActionRemoveMachine   = "remove-machine"
	ActionForgetMachine   = "forget-machine"
	ActionCreateProject   = "create-project"
	ActionReadProject     = "read-project"
	ActionRemoveProject   = "remove-project"
	ActionCreateApp       = "create-app"
	ActionReadApp         = "read-app"
	ActionChangeApp       = "change-app"
	ActionGoBack          = "go-back-app"
	ActionUpdateImage     = "update-image-app"
	ActionStartApp        = "start-app"
	ActionStopApp         = "stop-app"
	ActionRestartApp      = "restart-app"
	ActionRunApp          = "run-app"
	ActionApplyApp        = "apply-app"
	ActionRemoveApp       = "remove-app"
	ActionReadLogs        = "read-logs"
	ActionReadOperation   = "read-operation"
	ActionCancelOperation = "cancel-operation"
	ActionReadVolume      = "read-volume"
	ActionDeleteVolume    = "delete-volume"
	ActionPlanImport      = "plan-import"
	ActionImportProject   = "import-project"

	ActionAddRegistryCredential     = "add-registry-credential" //nolint:gosec // G101: an action, not a credential
	ActionListRegistryCredentials   = "list-registry-credentials"
	ActionReplaceRegistryCredential = "replace-registry-credential"
	ActionRemoveRegistryCredential  = "remove-registry-credential"

	ActionCreateSecret  = "create-secret"
	ActionListSecrets   = "list-secrets"
	ActionReadSecret    = "read-secret"
	ActionReplaceSecret = "replace-secret"
	ActionDeleteSecret  = "delete-secret"

	actionListenOnPublicAddress = "listen-on-public-address"
)

// Results of an action, as the audit log names them. An action that starts an
// operation has two other entries, which the store adds: one that says that it was
// accepted, and one with the result of the operation.
const (
	resultSuccess = "success"
	resultDenied  = "denied"
)

// AuditEntry says who did what, and when. Nori offers no way to edit or delete
// it.
type AuditEntry = store.AuditEntry

// AuditPage is a part of the audit log.
type AuditPage = store.AuditPage

// RecordPublicAddress records in the audit log that the server listens on an
// address that the internet may reach. Nori allows it, but recommends against
// it (ADR 0005).
func (c *Control) RecordPublicAddress(ctx context.Context, address string) error {
	return c.store.AddAuditEntry(ctx, nobody.entry(actionListenOnPublicAddress, address, resultSuccess))
}

// AuditLog returns the newest entries of the audit log, or the ones right before
// a page if older is what it has in Older.
func (c *Control) AuditLog(ctx context.Context, by Identity, older int64, limit int) (AuditPage, error) {
	if err := c.requireAdmin(ctx, by, actionListAuditLog, ""); err != nil {
		return AuditPage{}, err
	}
	return c.store.AuditLog(ctx, older, limit)
}
