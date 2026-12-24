package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
)

// AuditResult is what came of an action.
type AuditResult string

// Schema lists the results. The ones after accepted are how an operation ends.
func (AuditResult) Schema(huma.Registry) *huma.Schema {
	return enumOf("success", "denied", "accepted", app.Succeeded, app.Undone, app.Failed, app.Cancelled, app.Abandoned)
}

// AuditEntry says who did what, and when.
type AuditEntry struct {
	Time             time.Time        `json:"time" doc:"When it happened. In an entry with repeats, when they were counted, which is up to an hour after they happened"`
	User             string           `json:"user,omitempty" doc:"Name of the user, unless nobody could be identified"`
	AccessTokenName  string           `json:"access_token_name,omitempty" doc:"Name of the access token that was used, if any. For a machine that joins, the one that created its join token"`
	AccessTokenID    int64            `json:"access_token_id,omitempty" doc:"ID of that access token, which tells it apart from another one with the same name"`
	AccessTokenScope *Scope           `json:"access_token_scope,omitempty" doc:"What that access token covered then"`
	Action           string           `json:"action" doc:"What was done, or attempted"`
	Target           string           `json:"target,omitempty" doc:"What the action was about, if anything"`
	GrantedScope     *Scope           `json:"granted_scope,omitempty" doc:"What the new access token covers, if the action created one"`
	Operation        string           `json:"operation,omitempty" doc:"ID of the operation that the action started, if any. It has one entry for when it was accepted, and one with its result. An attempt to cancel it adds another one, of whoever made it"`
	Relaxed          *RelaxedByAction `json:"relaxed,omitempty" doc:"Which protections the action relaxed in its app, or would have if it was not denied, as the document of the app says it. For an import, it has what all its apps relaxed. It is missing if none was"`
	Result           AuditResult      `json:"result" doc:"Whether it was done, which is success, or denied. An operation is accepted first, and its other entry has how it ended. With undone, an app went back by itself to the revision from before"`
	Repeats          int64            `json:"repeats,omitempty" doc:"How many more times it was denied since the entry before that says the same. A caller that the server does not accept, and that keeps trying, leaves one of these entries per hour, and one when the server stops. An entry about a single time does not have it"`
}

// Relaxed is which protections of every app a document takes away, as its options say it.
type Relaxed struct {
	AddCapabilities   []string `json:"add_capabilities,omitempty" doc:"Capabilities that Podman does not give to every app"`
	GainNewPrivileges bool     `json:"gain_new_privileges,omitempty" doc:"Whether a program of the app can gain more privileges than the app started with"`
}

// RelaxedByAction is which protections an action took away from all its apps together.
type RelaxedByAction struct {
	Relaxed
	Apps map[string]Relaxed `json:"apps,omitempty" doc:"Which app of an import relaxes what, by the name of the app. The entry of any other action has its only app as the target"`
}

func relaxedOf(r app.RelaxedByAction) *RelaxedByAction {
	relaxed := RelaxedByAction{Relaxed: Relaxed(r.Relaxed)}
	if len(r.Apps) > 0 {
		relaxed.Apps = map[string]Relaxed{}
	}
	for name, byApp := range r.Apps {
		relaxed.Apps[name] = Relaxed(byApp)
	}
	return &relaxed
}

func auditEntryOf(e access.AuditEntry) (AuditEntry, error) {
	entry := AuditEntry{
		Time: e.Time, User: e.User, AccessTokenName: e.AccessTokenName, AccessTokenID: e.AccessTokenID,
		Action: e.Action, Target: e.Target, Operation: e.Operation, Result: AuditResult(e.Result), Repeats: e.Repeats,
	}
	acting, err := e.AccessTokenScope.Read()
	if err != nil {
		return AuditEntry{}, err
	}
	if acting != nil {
		scope := scopeOf(*acting)
		entry.AccessTokenScope = &scope
	}
	granted, err := e.GrantedScope.Read()
	if err != nil {
		return AuditEntry{}, err
	}
	if granted != nil {
		scope := scopeOf(*granted)
		entry.GrantedScope = &scope
	}
	relaxed, err := e.Relaxed.Read()
	if err != nil {
		return AuditEntry{}, err
	}
	if relaxed != nil {
		entry.Relaxed = relaxedOf(*relaxed)
	}
	return entry, nil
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
	register(r.api, huma.Operation{
		OperationID: "list-audit-log",
		Method:      http.MethodGet,
		Path:        AuditLogPath,
		Summary:     "List the audit log in parts, from the newest entries to the oldest",
	}, []failure{permissionDenied}, func(ctx context.Context, request *struct {
		Limit  int   `query:"limit" minimum:"1" maximum:"1000" default:"100" doc:"How many entries to list"`
		Before int64 `query:"before" minimum:"1" doc:"Lists the entries right before those of another answer, which has this number as older. Without it, the newest are listed"`
	},
	) (*listResponse, error) {
		page, err := r.control.AuditLog(ctx, identityFrom(ctx), request.Before, request.Limit)
		if err != nil {
			return nil, err
		}
		log := AuditLog{Entries: []AuditEntry{}, Older: page.Older} // an empty list is [] in JSON, not null
		for i := range page.Entries {
			entry, err := auditEntryOf(page.Entries[i])
			if err != nil {
				return nil, err
			}
			log.Entries = append(log.Entries, entry)
		}
		return &listResponse{Body: log}, nil
	})
}
