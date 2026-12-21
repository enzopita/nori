package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
)

// AuditEntry says who did what, and when.
type AuditEntry struct {
	Time            time.Time `json:"time" doc:"When it happened"`
	User            string    `json:"user,omitempty" doc:"Name of the user, unless nobody could be identified"`
	AccessTokenName string    `json:"access_token_name,omitempty" doc:"Name of the access token that was used, if any. For a machine that joins, the one that created its join token"`
	Action          string    `json:"action" doc:"What was done, or attempted"`
	Target          string    `json:"target,omitempty" doc:"What the action was about, if anything"`
	Result          string    `json:"result" enum:"success,denied" doc:"Whether it was done, or denied"`
}

// AuditLog is the newest part of the audit log.
type AuditLog struct {
	Entries []AuditEntry `json:"entries" doc:"Entries, oldest first"`
}

// registerAuditLog offers the audit log only to be read.
func (r routes) registerAuditLog() {
	type listResponse struct{ Body AuditLog }
	huma.Register(r.api, huma.Operation{
		OperationID: "list-audit-log",
		Method:      http.MethodGet,
		Path:        AuditLogPath,
		Summary:     "List the newest entries of the audit log",
		Errors:      []int{http.StatusForbidden},
	}, func(ctx context.Context, request *struct {
		Limit int `query:"limit" minimum:"1" default:"100" doc:"How many of the newest entries to list"`
	},
	) (*listResponse, error) {
		entries, err := r.control.AuditLog(ctx, identityFrom(ctx), request.Limit)
		if err != nil {
			return nil, apiError(err)
		}
		return &listResponse{Body: AuditLog{Entries: each(entries, func(e access.AuditEntry) AuditEntry { return AuditEntry(e) })}}, nil
	})
}
