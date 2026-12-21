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
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

const (
	// WhoAmIPath is where a caller learns who the server thinks it is.
	WhoAmIPath = "/api/v1/whoami"
	// AccessTokensPath is where access tokens are managed.
	AccessTokensPath = "/api/v1/access-tokens" //nolint:gosec // G101: a path, not a credential
	// AuditLogPath is where the audit log is read.
	AuditLogPath = "/api/v1/audit-log"

	openAPIPath = "/api/openapi.json"
)

// NewHandler returns the whole API of the server with this fingerprint. It
// answers nothing, not even which paths exist, to a caller without a valid
// access token.
func NewHandler(s *store.Store, server trust.Fingerprint) (http.Handler, error) {
	config := huma.DefaultConfig("Nori", "1")
	// The documentation page would load scripts from another site.
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil // they only link responses to SchemasPath
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"accessToken": {Type: "http", Scheme: "bearer"},
	}
	config.Security = []map[string][]string{{"accessToken": {}}}

	mux := http.NewServeMux()
	api := humago.New(mux, config)
	registerWhoAmI(api)
	registerAccessTokens(api, s, server)
	registerAuditLog(api, s)
	document, err := json.Marshal(api.OpenAPI())
	if err != nil {
		return nil, err
	}
	mux.HandleFunc("GET "+openAPIPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/openapi+json")
		_, _ = w.Write(document)
	})
	return authenticate(s, mux), nil
}

func registerWhoAmI(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "whoami",
		Method:      http.MethodGet,
		Path:        WhoAmIPath,
		Summary:     "Show the user and the permission of the access token in use",
	}, func(ctx context.Context, _ *struct{}) (*whoAmIResponse, error) {
		return &whoAmIResponse{Body: identityFrom(ctx)}, nil
	})
}

type whoAmIResponse struct{ Body access.Identity }

type identityKey struct{}

func identityFrom(ctx context.Context) access.Identity {
	return ctx.Value(identityKey{}).(access.Identity)
}

func authenticate(s *store.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		identity, err := access.Authenticate(r.Context(), s, token)
		switch {
		case errors.Is(err, access.ErrUnauthenticated):
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, huma.Error401Unauthorized("the access token is missing or not valid"))
		case err != nil:
			writeError(w, internalError(fmt.Errorf("check an access token: %w", err)))
		default:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, identity)))
		}
	})
}

// apiError is how the API answers when an action was not possible. The caller
// learns why when it can do something about it. Anything else is a failure of
// the server.
func apiError(err error) error {
	_, denied := errors.AsType[access.DeniedError](err)
	switch {
	case denied:
		return huma.Error403Forbidden(err.Error())
	case errors.Is(err, access.ErrTokenNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, access.ErrTokenNameTaken), errors.Is(err, access.ErrLastAdminToken):
		return huma.Error409Conflict(err.Error())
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

func writeError(w http.ResponseWriter, err huma.StatusError) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(err.GetStatus())
	_ = json.NewEncoder(w).Encode(err)
}
