// Package api is the HTTP API of the server. The command line has no other way
// to reach the data.
package api

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/trust"
)

const (
	// WhoAmIPath is where a caller learns who the server thinks it is.
	WhoAmIPath = "/api/v1/whoami"
	// AccessTokensPath is where access tokens are managed.
	AccessTokensPath = "/api/v1/access-tokens" //nolint:gosec // G101: a path, not a credential
	// AuditLogPath is where the audit log is read.
	AuditLogPath = "/api/v1/audit-log"
	// MachinesPath is where machines are listed, accepted, removed and forgotten.
	MachinesPath = "/api/v1/machines"
	// ProjectsPath is where projects are created and listed.
	ProjectsPath = "/api/v1/projects"
	// AppsPath is where the apps of every project are listed. The ones of a project
	// are created and listed in its own path.
	AppsPath = "/api/v1/apps"
	// VolumesPath is where the volumes of every project are listed.
	VolumesPath = "/api/v1/volumes"
	// OperationsPath is where operations are followed.
	OperationsPath = "/api/v1/operations"
	// ImportPlansPath is where a Compose file becomes a plan. It creates nothing.
	ImportPlansPath = "/api/v1/import-plans"
	// ImportsPath is where a Compose file becomes a project.
	ImportsPath = "/api/v1/imports"
	// ContainersPath is where containers are listed.
	ContainersPath = "/api/v1/containers"
	// RequestKeysPath is where a caller learns what a request with a key did.
	RequestKeysPath = "/api/v1/request-keys"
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
func NewHandler(control *access.Control, projects *project.Manager, agents Agents, authority *trust.Authority, listensOn string) (http.Handler, error) {
	huma.DefaultArrayNullable = false // no list is null, not even an empty one
	config := huma.DefaultConfig("Nori", "1")
	// The documentation page would load scripts from another site.
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil // they only link responses to SchemasPath
	config.Formats = map[string]huma.Format{"application/json": exactJSON, "json": exactJSON}
	config.Transformers = append(config.Transformers, withCode)
	config.RejectUnknownQueryParameters = true
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"accessToken": {Type: "http", Scheme: "bearer"},
		"joinToken":   {Type: "http", Scheme: "bearer"},
	}
	config.Security = []map[string][]string{{"accessToken": {}}}
	var operations []*huma.Operation
	config.OnAddOperation = append(config.OnAddOperation, func(_ *huma.OpenAPI, added *huma.Operation) {
		operations = append(operations, added)
	})

	mux := http.NewServeMux()
	api := &gatheredAPI{API: humago.New(mux, config)}
	r := routes{api: api, control: control, projects: projects, agents: agents, authority: authority, listensOn: listensOn}
	r.registerWhoAmI()
	r.registerAccessTokens()
	r.registerAuditLog()
	r.registerMachines()
	r.registerProjects()
	r.registerProjectRemoval()
	r.registerForgetting()
	r.registerApps()
	r.registerRevisions()
	r.registerLogs()
	r.registerFollowLogs()
	r.registerVolumes()
	r.registerRegistryCredentials()
	r.registerSecrets()
	r.registerSecretReplacement()
	r.registerOperations()
	r.registerImports()
	r.registerContainers()
	r.registerRequestKeys()
	r.registerCertificateAuthority()
	api.addOperations()
	described, err := documentOf(api.OpenAPI())
	if err != nil {
		return nil, err
	}
	keepWhatRequestsNeed(api.OpenAPI(), operations)
	mux.Handle("GET "+openAPIPath, described)
	return authenticate(control, memory.GiveBackAfterLarge(keepDeadlines(withCodes(mux)))), nil
}

// exactJSON is JSON that can only mean one thing. The package json changes a text that
// is not Unicode, so an app would receive another one than the person wrote.
var exactJSON = huma.Format{
	Marshal: huma.DefaultJSONFormat.Marshal,
	Unmarshal: func(data []byte, into any) error {
		if !jsontext.Value(data).IsValid() {
			return errors.New("it is not valid JSON")
		}
		return huma.DefaultJSONFormat.Unmarshal(data, into)
	},
}

// keepDeadlines hides from a handler how to change the deadlines of a request.
// Huma would replace the one that the server gives to every request with one of
// its own, only for the bodies that it reads.
func keepDeadlines(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(deadlinesKept{w}, r)
	})
}

// deadlinesKept is an answer whose deadlines only this package can change.
type deadlinesKept struct{ http.ResponseWriter }

// waitFor gives the request of an operation this long to arrive, instead of what the
// server gives to every request.
func waitFor(limit time.Duration) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		_, w := humago.Unwrap(ctx)
		if hidden, ok := w.(deadlinesKept); ok {
			w = hidden.ResponseWriter
		}
		if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(limit)); err != nil {
			slog.Error("a large request has only as long as any other to arrive", "error", err)
		}
		next(ctx)
	}
}

// routes registers the operations of the API.
type routes struct {
	api       *gatheredAPI
	control   *access.Control
	projects  *project.Manager
	agents    Agents
	authority *trust.Authority
	listensOn string // address of the server
}

// gatheredAPI is the API while the server gathers its operations, before it has any.
//
// Go gives back a page of memory only when nothing in it is in use. What describes a
// request stays, and what describes an answer goes once the document of the API is there.
// If each operation made both, holes of 500 KB would stay between what stays. So all that
// goes is made at once, after the requests, and lies together.
type gatheredAPI struct {
	huma.API
	requests []reflect.Type // the body of each request
	describe []func()       // describes the answers of an operation
	add      []func()       // adds an operation
}

func (a *gatheredAPI) addOperations() {
	for _, body := range a.requests {
		a.describeType(body)
	}
	for _, describe := range a.describe {
		describe()
	}
	for _, add := range a.add {
		add()
	}
	a.requests, a.describe, a.add = nil, nil, nil // they hold every description
}

// describeType adds the schema of a type with a name, or of what a list or a map of it
// has. Huma gives any other type a name that depends on its operation.
func (a *gatheredAPI) describeType(described reflect.Type) {
	for described.Kind() == reflect.Slice || described.Kind() == reflect.Map || described.Kind() == reflect.Pointer {
		described = described.Elem()
	}
	if described.Kind() == reflect.Struct && described.Name() != "" {
		a.OpenAPI().Components.Schemas.Schema(described, true, "")
	}
}

// registerRead adds an operation that changes nothing. It finds a D, and answer says it in
// the format of the API.
func registerRead[I, D, B any](
	r routes, operation huma.Operation, named []failure, answer func(D) B,
	find func(ctx context.Context, by access.Identity, request *I) (D, error),
) {
	register(r, operation, named, func(ctx context.Context, request *I) (nothing B, err error) {
		found, err := find(ctx, identityFrom(ctx), request)
		if err != nil {
			return nothing, err
		}
		return answer(found), nil
	})
}

// register adds an operation whose handler returns the body of the answer, with the ways in
// which it can fail besides the ones that every operation shares. An error of another kind
// is a failure of the server.
func register[I, B any](r routes, operation huma.Operation, named []failure, handler func(context.Context, *I) (B, error)) {
	type response struct{ Body B }
	add(r, operation, named, func(ctx context.Context, request *I) (*response, error) {
		body, err := handler(ctx, request)
		if err != nil {
			return nil, err
		}
		return &response{body}, nil
	})
}

// add adds an operation with a response of Huma to the API, once addOperations runs. The
// operation describes an answer that is not in JSON.
//
// The binary has a copy of this function for each operation, and nearly all of the binary
// is in memory. So what does not need the types is in gather, which it has only once.
func add[I, O any](r routes, operation huma.Operation, named []failure, handler func(context.Context, *I) (*O, error)) {
	gathered := r.api.gather(operation, named, reflect.TypeFor[I](), reflect.TypeFor[O]())
	r.api.add = append(r.api.add, func() {
		failures := gathered.failures // or each handler would keep the whole description in memory
		huma.Register(r.api.API, gathered.Operation, func(ctx context.Context, request *I) (*O, error) {
			response, err := handler(ctx, request)
			if err != nil {
				return nil, answerTo(err, failures)
			}
			return response, nil
		})
	})
}

// gatheredOperation is an operation that waits for addOperations.
type gatheredOperation struct {
	huma.Operation
	failures []failure // every way in which it can fail
}

// gather keeps what there is to describe about an operation that takes a request and
// returns a response, and returns the operation as it has to be once that is described.
func (a *gatheredAPI) gather(operation huma.Operation, named []failure, request, response reflect.Type) *gatheredOperation {
	body, takesBody := request.FieldByName("Body")
	if takesBody {
		a.requests = append(a.requests, body.Type)
	} else {
		operation.Middlewares = append(operation.Middlewares, refuseBody)
	}
	if operation.Method != http.MethodGet && strings.Contains(operation.Path, "{project}/") {
		named = append(slices.Clone(named), projectReserved, projectPartlyRemoved) // nothing of such a project changes
	}
	gathered := &gatheredOperation{operation, failuresOf(named, takesBody)}
	a.describe = append(a.describe, func() {
		if answer, ok := response.FieldByName("Body"); ok {
			a.describeType(answer.Type)
		}
		described := describe(gathered.failures, a.OpenAPI().Components.Schemas)
		maps.Copy(described, gathered.Responses)
		gathered.Responses = described
	})
	return gathered
}

// Identity is who the server says is behind an access token.
type Identity struct {
	User       string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission `json:"permission" doc:"What the access token allows, over what its scope covers"`
	Scope      Scope      `json:"scope" doc:"What the access token covers"`
}

func (r routes) registerWhoAmI() {
	register(r, huma.Operation{
		OperationID: "whoami",
		Method:      http.MethodGet,
		Path:        WhoAmIPath,
		Summary:     "Show the user and the permission of the access token in use, and what it covers",
	}, nil, func(ctx context.Context, _ *struct{}) (Identity, error) {
		identity := identityFrom(ctx)
		return Identity{User: identity.User, Permission: Permission(identity.Permission), Scope: scopeOf(identity.Scope)}, nil
	})
}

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
		if err != nil {
			writeError(w, answerTo(fmt.Errorf("check a token: %w", err), []failure{unauthenticated}))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	})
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
