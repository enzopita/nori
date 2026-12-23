// Package api is the HTTP API of the server. The command line has no other way
// to reach the data.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/trust"
)

const (
	// WhoAmIPath is where a caller learns who the server thinks it is.
	WhoAmIPath = "/api/v1/whoami"
	// AccessTokensPath is where access tokens are managed.
	AccessTokensPath = "/api/v1/access-tokens" //nolint:gosec // G101: a path, not a credential
	// AuditLogPath is where the audit log is read.
	AuditLogPath = "/api/v1/audit-log"
	// MachinesPath is where machines are listed, accepted and removed.
	MachinesPath = "/api/v1/machines"
	// ContainersPath is where containers are listed.
	ContainersPath = "/api/v1/containers"
	// JoinTokensPath is where join tokens are created.
	JoinTokensPath = "/api/v1/join-tokens" //nolint:gosec // G101: a path, not a credential
	// JoinPath is where a machine joins, with a join token.
	JoinPath = "/api/v1/join"
	// CertificateAuthorityPath is where the certificate authority is shown.
	CertificateAuthorityPath = "/api/v1/certificate-authority"

	openAPIPath = "/api/openapi.json"
)

// NewHandler returns the whole API of the server with a certificate authority,
// which listens on an address. It answers nothing, not even which paths exist, to
// a caller without a valid access token. A valid join token lets a machine join,
// and nothing else.
func NewHandler(control *access.Control, agents Agents, authority *trust.Authority, listensOn string) (http.Handler, error) {
	config := huma.DefaultConfig("Nori", "1")
	// The documentation page would load scripts from another site.
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil // they only link responses to SchemasPath
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"accessToken": {Type: "http", Scheme: "bearer"},
		"joinToken":   {Type: "http", Scheme: "bearer"},
	}
	config.Security = []map[string][]string{{"accessToken": {}}}

	mux := http.NewServeMux()
	api := humago.New(mux, config)
	r := routes{api: api, control: control, agents: agents, authority: authority, listensOn: listensOn}
	r.registerWhoAmI()
	r.registerAccessTokens()
	r.registerAuditLog()
	r.registerMachines()
	r.registerContainers()
	r.registerCertificateAuthority()
	document, err := json.Marshal(api.OpenAPI())
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET "+openAPIPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/openapi+json")
		_, _ = w.Write(document) //nolint:errcheck // it fails when the client left, and nobody is there to tell
	})
	return authenticate(control, keepDeadlines(mux)), nil
}

// keepDeadlines hides from a handler how to change the deadlines of a request.
// Huma would replace the one that the server gives to every request with one of
// its own, only for the bodies that it reads.
func keepDeadlines(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(struct{ http.ResponseWriter }{w}, r)
	})
}

// routes registers the operations of the API.
type routes struct {
	api       huma.API
	control   *access.Control
	agents    Agents
	authority *trust.Authority
	listensOn string // address of the server
}

// register adds an operation to the API. Each one declares that it answers 401,
// because authenticate refuses a caller without a valid token before any of them.
func register[I, O any](api huma.API, operation huma.Operation, handler func(context.Context, *I) (*O, error)) {
	operation.Errors = append(operation.Errors, http.StatusUnauthorized)
	huma.Register(api, operation, handler)
}

// Identity is who the server says is behind an access token.
type Identity struct {
	User       string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission `json:"permission" doc:"What the access token allows"`
}

func (r routes) registerWhoAmI() {
	type response struct{ Body Identity }
	register(r.api, huma.Operation{
		OperationID: "whoami",
		Method:      http.MethodGet,
		Path:        WhoAmIPath,
		Summary:     "Show the user and the permission of the access token in use",
	}, func(ctx context.Context, _ *struct{}) (*response, error) {
		identity := identityFrom(ctx)
		return &response{Body: Identity{User: identity.User, Permission: Permission(identity.Permission)}}, nil
	})
}

// How the API answers a caller without a valid token.
const (
	challengeHeader        = "WWW-Authenticate"
	challenge              = "Bearer"
	unauthenticatedMessage = "the token is missing or not valid"
)

type callerKey struct{}

// identityFrom returns who makes the request, and joiningFrom which machine
// asks to join with it.
func identityFrom(ctx context.Context) access.Identity { return callerFrom[access.Identity](ctx) }
func joiningFrom(ctx context.Context) access.Joining   { return callerFrom[access.Joining](ctx) }

// callerFrom returns the caller that authenticate found. It wraps every
// handler, so a request without the caller that a handler expects is a mistake
// in this package.
func callerFrom[T any](ctx context.Context) T {
	caller, ok := ctx.Value(callerKey{}).(T)
	if !ok {
		panic("api: a handler ran without authenticate")
	}
	return caller
}

func authenticate(control *access.Control, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		var caller any
		var err error
		if r.Method == http.MethodPost && r.URL.Path == JoinPath {
			caller, err = control.AuthenticateJoinToken(r.Context(), token)
		} else {
			caller, err = control.Authenticate(r.Context(), token)
		}
		switch {
		case errors.Is(err, access.ErrUnauthenticated):
			w.Header().Set(challengeHeader, challenge)
			writeError(w, huma.Error401Unauthorized(unauthenticatedMessage))
		case err != nil:
			writeError(w, internalError(fmt.Errorf("check a token: %w", err)))
		default:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
		}
	})
}

// apiError is how the API answers when an action was not possible. The caller
// learns why when it can do something about it. Anything else is a failure of
// the server.
func apiError(err error) error {
	_, denied := errors.AsType[access.DeniedError](err)
	switch {
	case errors.Is(err, access.ErrUnauthenticated):
		// The token stopped being valid after the request was authenticated.
		return huma.ErrorWithHeaders(huma.Error401Unauthorized(unauthenticatedMessage), http.Header{challengeHeader: {challenge}})
	case denied:
		return huma.Error403Forbidden(err.Error())
	case errors.Is(err, access.ErrTokenNotFound), errors.Is(err, access.ErrMachineNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, access.ErrTokenNameTaken), errors.Is(err, access.ErrLastAdminToken),
		errors.Is(err, access.ErrMachineNameTaken), errors.Is(err, access.ErrOtherRefusal):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, access.ErrNotCertificateRequest):
		return huma.Error422UnprocessableEntity(err.Error())
	default:
		return internalError(err)
	}
}

// internalError writes a failure of the server to its log, and answers without
// it: it means nothing to the caller, and could tell a stranger how the server
// works.
func internalError(err error) huma.StatusError {
	slog.Error("a request failed", "error", err)
	return huma.Error500InternalServerError("the server failed, and its log says why")
}

// each converts every item. The result is never nil, so that an empty list is
// [] in JSON, not null.
func each[T, U any](items []T, convert func(T) U) []U {
	converted := make([]U, 0, len(items))
	for _, item := range items {
		converted = append(converted, convert(item))
	}
	return converted
}

func writeError(w http.ResponseWriter, err huma.StatusError) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(err.GetStatus())
	_ = json.NewEncoder(w).Encode(err) //nolint:errcheck // it fails when the client left, and nobody is there to tell
}
