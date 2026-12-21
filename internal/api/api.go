// Package api is the HTTP API of the server. The command line has no other way
// to reach the data.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// WhoAmIPath is where a caller learns who the server thinks it is.
const WhoAmIPath = "/api/v1/whoami"

const openAPIPath = "/api/openapi.json"

// NewHandler returns the whole API. It answers nothing, not even which paths
// exist, to a caller without a valid access token.
func NewHandler(s *store.Store) (http.Handler, error) {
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
	register(api)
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

func register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "whoami",
		Method:      http.MethodGet,
		Path:        WhoAmIPath,
		Summary:     "Show the user and the permission of the access token in use",
	}, func(ctx context.Context, _ *struct{}) (*response[access.Identity], error) {
		return &response[access.Identity]{Body: identityFrom(ctx)}, nil
	})
}

type response[T any] struct{ Body T }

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
			writeError(w, huma.Error500InternalServerError("the server could not check the access token"))
		default:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, identity)))
		}
	})
}

func writeError(w http.ResponseWriter, err huma.StatusError) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(err.GetStatus())
	_ = json.NewEncoder(w).Encode(err)
}
