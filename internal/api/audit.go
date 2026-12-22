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
	Time            time.Time `json:"time" doc:"When it happened. In an entry with repeats, when they were counted, which is up to an hour after they happened"`
	User            string    `json:"user,omitempty" doc:"Name of the user, unless nobody could be identified"`
	AccessTokenName string    `json:"access_token_name,omitempty" doc:"Name of the access token that was used, if any. For a machine that joins, the one that created its join token"`
	AccessTokenID   int64     `json:"access_token_id,omitempty" doc:"ID of that access token, which tells it apart from another one with the same name"`
	Action          string    `json:"action" doc:"What was done, or attempted"`
	Target          string    `json:"target,omitempty" doc:"What the action was about, if anything"`
	Result          string    `json:"result" enum:"success,denied" doc:"Whether it was done, or denied"`
	Repeats         int64     `json:"repeats,omitempty" doc:"How many more times it was denied since the entry before that says the same. A caller that the server does not accept, and that keeps trying, leaves one of these entries per hour, and one when the server stops. An entry about a single time does not have it"`
}

// AuditLogMaxEntries is how many entries of the audit log the API gives at a
// time.
const AuditLogMaxEntries = 1000

// AuditLog is a part of the audit log.
type AuditLog struct {
	Entries []AuditEntry `json:"entries" doc:"Entries, oldest first"`
	Older   int64        `json:"older,omitempty" doc:"What to give as before to get the entries right before these. It is missing when these start with the first one"`
}

// registerAuditLog offers the audit log only to be read.
func (r routes) registerAuditLog() {
	type listResponse struct{ Body AuditLog }
	huma.Register(r.api, huma.Operation{
		OperationID: "list-audit-log",
		Method:      http.MethodGet,
		Path:        AuditLogPath,
		Summary:     "List the audit log in parts, from the newest entries to the oldest",
		Errors:      []int{http.StatusForbidden},
	}, func(ctx context.Context, request *struct {
		Limit  int   `query:"limit" minimum:"1" maximum:"1000" default:"100" doc:"How many entries to list"`
		Before int64 `query:"before" minimum:"1" doc:"Lists the entries right before those of another answer, which has this number as older. Without it, the newest are listed"`
	},
	) (*listResponse, error) {
		page, err := r.control.AuditLog(ctx, identityFrom(ctx), request.Before, request.Limit)
		if err != nil {
			return nil, apiError(err)
		}
		return &listResponse{Body: AuditLog{
			Entries: each(page.Entries, func(e access.AuditEntry) AuditEntry { return AuditEntry(e) }),
			Older:   page.Older,
		}}, nil
	})
}
