package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// AuditLog is the newest part of the audit log.
type AuditLog struct {
	Entries []access.AuditEntry `json:"entries" doc:"Entries, oldest first"`
}

// registerAuditLog offers the audit log only to read: no one can edit or
// delete its entries.
func registerAuditLog(api huma.API, s *store.Store) {
	type listResponse struct{ Body AuditLog }
	huma.Register(api, huma.Operation{
		OperationID: "list-audit-log",
		Method:      http.MethodGet,
		Path:        AuditLogPath,
		Summary:     "List the newest entries of the audit log",
		Errors:      []int{http.StatusForbidden},
	}, func(ctx context.Context, request *struct {
		Limit int `query:"limit" minimum:"1" default:"100" doc:"How many of the newest entries to list"`
	},
	) (*listResponse, error) {
		entries, err := access.AuditLog(ctx, s, identityFrom(ctx), request.Limit)
		if err != nil {
			return nil, apiError(err)
		}
		return &listResponse{Body: AuditLog{Entries: entries}}, nil
	})
}
