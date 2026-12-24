package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

// Code tells an error apart from the others, for a tool. It never changes, which
// the text beside it can do.
type Code string

// Error is how the API answers when it does not do what it was asked. It never has
// a value that the caller sent, because a secret can be in the wrong place.
type Error struct {
	Status int          `json:"status" doc:"Status of the answer"`
	Code   Code         `json:"code" doc:"What went wrong, for a tool. It never changes, unlike the text"`
	Detail string       `json:"detail" doc:"What went wrong, for a person"`
	Errors []FieldError `json:"errors,omitempty" doc:"What is wrong with each field, if the request is not valid"`
	// Operation has the name that it has in the errors of the command.
	Operation string   `json:"operation,omitempty" doc:"ID of the operation that has to end first, if the code is operation-running"`
	Current   *SeenApp `json:"current,omitempty" doc:"The app that has the name now, with its revision, if the code is revision-changed"`
	Drift     []Drift  `json:"drift,omitempty" doc:"What is not as Nori recorded it in the app, if the code is drift"`
}

// FieldError says what is wrong with a field of a request.
type FieldError struct {
	Location string `json:"location" doc:"Which field it is, such as body.name or query.limit. Its value is never here"`
	Message  string `json:"message" doc:"What is wrong with it, for a person"`
}

// Error returns the whole text, for a person.
func (e *Error) Error() string {
	var text strings.Builder
	text.WriteString(e.Detail)
	for _, field := range e.Errors {
		fmt.Fprintf(&text, ": %s (%s)", field.Message, printable(field.Location))
	}
	return text.String()
}

// GetStatus returns the status of the answer.
func (e *Error) GetStatus() int { return e.Status }

// GetHeaders returns the headers that the answer needs, if any.
func (e *Error) GetHeaders() http.Header {
	if e.Status != http.StatusUnauthorized {
		return nil
	}
	return http.Header{"Www-Authenticate": {"Bearer"}}
}

// problemType is the type of an error in JSON (RFC 9457).
const problemType = "application/problem+json"

// ContentType returns the type of the answer.
func (e *Error) ContentType(string) string { return problemType }

// failure is one way in which an operation of the API can fail. To add one,
// declare it below and name it in the operations that can fail like that, which
// return its cause.
type failure struct {
	status int
	code   Code
	cause  error  // what an operation returns, if it is an operation that finds the failure
	detail string // for a person. If it is empty, the error that the operation returned says it
}

// The failures that the operations find.
var (
	permissionDenied     = failure{status: http.StatusForbidden, code: "permission-denied", cause: access.ErrDenied}
	accessTokenNotFound  = failure{status: http.StatusNotFound, code: "access-token-not-found", cause: access.ErrTokenNotFound}
	accessTokenNameTaken = failure{status: http.StatusConflict, code: "access-token-name-taken", cause: access.ErrTokenNameTaken}
	lastAdminToken       = failure{status: http.StatusConflict, code: "last-admin-token", cause: access.ErrLastAdminToken}
	machineNotFound      = failure{status: http.StatusNotFound, code: "machine-not-found", cause: access.ErrMachineNotFound}
	machineInUse         = failure{status: http.StatusConflict, code: "in-use", cause: project.ErrMachineInUse}
	machineChanged       = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrMachineChanged}
	projectNotFound      = failure{status: http.StatusNotFound, code: "project-not-found", cause: access.ErrProjectNotFound}
	refusalChanged       = failure{status: http.StatusConflict, code: "refusal-changed", cause: access.ErrOtherRefusal}
	projectNameTaken     = failure{status: http.StatusConflict, code: "project-name-taken", cause: project.ErrNameTaken}
	tooManyProjects      = failure{status: http.StatusConflict, code: "too-many-projects", cause: project.ErrTooMany}
	planChanged          = failure{status: http.StatusConflict, code: "plan-changed", cause: project.ErrPlanChanged}
	projectChanged       = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrProjectChanged}
	projectReserved      = failure{status: http.StatusConflict, code: "operation-running", cause: access.ErrReserved}
	projectPartlyRemoved = failure{status: http.StatusConflict, code: "project-partly-removed", cause: access.ErrPartlyRemoved}
	volumesNotConfirmed  = failure{status: http.StatusConflict, code: "volumes-not-confirmed", cause: project.ErrVolumesNotConfirmed}
	appNotFound          = failure{status: http.StatusNotFound, code: "app-not-found", cause: project.ErrAppNotFound}
	appNameTaken         = failure{status: http.StatusConflict, code: "app-name-taken", cause: project.ErrAppNameTaken}
	portInUse            = failure{status: http.StatusConflict, code: "in-use", cause: project.ErrPortInUse, detail: project.ErrPortInUse.Error()}

	revisionNotFound           = failure{status: http.StatusNotFound, code: "revision-not-found", cause: project.ErrRevisionNotFound}
	cannotGoBack               = failure{status: http.StatusConflict, code: "cannot-go-back", cause: project.ErrCannotGoBack}
	logsUnreadable             = failure{status: http.StatusServiceUnavailable, code: "logs-unreadable", cause: app.ErrLogsUnreadable}
	registryCredentialExists   = failure{status: http.StatusConflict, code: "registry-credential-exists", cause: project.ErrRegistryCredentialExists}
	registryCredentialNotFound = failure{status: http.StatusNotFound, code: "registry-credential-not-found", cause: project.ErrRegistryCredentialNotFound}
	secretNotFound             = failure{status: http.StatusNotFound, code: "secret-not-found", cause: project.ErrSecretNotFound}
	secretNameTaken            = failure{status: http.StatusConflict, code: "secret-name-taken", cause: project.ErrSecretNameTaken}
	secretInUse                = failure{status: http.StatusConflict, code: "in-use", cause: project.ErrSecretInUse}
	secretChanged              = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrOtherSecret}
	secretUsesChanged          = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrSecretUsesChanged}
	revisionChanged            = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrRevisionChanged}
	drift                      = failure{status: http.StatusConflict, code: "drift", cause: project.ErrDrift}
	appOutdated                = failure{status: http.StatusConflict, code: "app-outdated", cause: project.ErrAppOutdated}
	operationRunning           = failure{status: http.StatusConflict, code: "operation-running", cause: project.ErrBusy}
	appInUse                   = failure{status: http.StatusConflict, code: "in-use", cause: project.ErrAppInUse}
	appIsJob                   = failure{status: http.StatusConflict, code: "app-is-job", cause: project.ErrJob}
	appIsNotJob                = failure{status: http.StatusConflict, code: "app-is-not-job", cause: project.ErrNotJob}
	dependencyGone             = failure{status: http.StatusConflict, code: "dependency-gone", cause: project.ErrDependencyGone}
	operationNotFound          = failure{status: http.StatusNotFound, code: "operation-not-found", cause: project.ErrOperationNotFound}
	machineRequired            = failure{status: http.StatusUnprocessableEntity, code: "machine-required", cause: project.ErrMachineRequired}
	machineOffline             = failure{status: http.StatusServiceUnavailable, code: "machine-offline", cause: project.ErrMachineOffline}
	volumeNotFound             = failure{status: http.StatusNotFound, code: "volume-not-found", cause: project.ErrVolumeNotFound}
	volumeInUse                = failure{status: http.StatusConflict, code: "in-use", cause: project.ErrVolumeInUse}
	volumeChanged              = failure{status: http.StatusConflict, code: "revision-changed", cause: project.ErrOtherVolume}
	volumeElsewhere            = failure{status: http.StatusConflict, code: "volume-on-another-machine", cause: project.ErrVolumeElsewhere}
	machineNameTaken           = failure{status: http.StatusConflict, code: "machine-name-taken", cause: access.ErrMachineNameTaken}
	tooLateToCancel            = failure{status: http.StatusConflict, code: "too-late-to-cancel", cause: project.ErrTooLate}
	requestKeyNotFound         = failure{status: http.StatusNotFound, code: "request-key-not-found", cause: access.ErrRequestKeyNotFound}
	requestKeyReused           = failure{status: http.StatusUnprocessableEntity, code: "request-key-reused", cause: access.ErrRequestKeyReused}
)

// The failures of every operation, which none has to name.
var (
	// An access token can also stop being valid after the request was
	// authenticated.
	unauthenticated = failure{
		status: http.StatusUnauthorized, code: "unauthenticated",
		cause: access.ErrUnauthenticated, detail: "the token is missing or not valid",
	}
	invalidRequest = failure{status: http.StatusUnprocessableEntity, code: "invalid-request", detail: "the request is not valid"}
	internal       = failure{status: http.StatusInternalServerError, code: "internal-error", detail: "the server failed, and its log says why"}
)

// The failures of every operation that takes a body.
var (
	malformedRequest     = failure{status: http.StatusBadRequest, code: "malformed-request", detail: "the request needs a body, in JSON that is valid, with its text in Unicode, and no name twice in the same object"}
	requestTimeout       = failure{status: http.StatusRequestTimeout, code: "request-timeout", detail: "the request took too long to arrive"}
	requestTooLarge      = failure{status: http.StatusRequestEntityTooLarge, code: "request-too-large", detail: "the request is too large"}
	unsupportedMediaType = failure{status: http.StatusUnsupportedMediaType, code: "unsupported-media-type", detail: "the body needs to be in JSON"}
)

// The failures of a request that reaches no operation.
var (
	pathNotFound     = failure{status: http.StatusNotFound, code: "path-not-found", detail: "the API does not have this path"}
	methodNotAllowed = failure{status: http.StatusMethodNotAllowed, code: "method-not-allowed", detail: "this path of the API does not have this method"}
)

// answer is how the API says that an operation failed with an error.
func (f failure) answer(err error) *Error {
	answer := &Error{Status: f.status, Code: f.code, Detail: f.detail}
	if answer.Detail == "" {
		answer.Detail = err.Error()
	}
	if busy, ok := errors.AsType[project.BusyError](err); ok {
		answer.Operation = busy.Operation
	}
	if reserved, ok := errors.AsType[access.ReservedError](err); ok {
		answer.Operation = reserved.Operation
	}
	if other, ok := errors.AsType[project.OtherRevisionError](err); ok {
		answer.Current = &SeenApp{ID: AppID(other.Current.App), Revision: other.Current.Revision}
	}
	if different, ok := errors.AsType[project.DriftError](err); ok {
		answer.Drift = driftOf(different.Drift)
	}
	return answer
}

// answerTo is how the API says that an operation returned an error, if it can fail
// like that. The caller learns why when it can do something about it. Anything else
// is a failure of the server.
func answerTo(err error, failures []failure) *Error {
	if answer, ok := errors.AsType[*Error](err); ok {
		return answer
	}
	for _, f := range failures {
		if f.cause != nil && errors.Is(err, f.cause) {
			return f.answer(err)
		}
	}
	return internalError(err)
}

// internalError writes a failure of the server to its log, and answers without
// it: it means nothing to the caller, and could tell a stranger how the server
// works.
func internalError(err error) *Error {
	slog.Error("a request failed", "error", err)
	return internal.answer(err)
}

// InvalidField is how the API refuses a request because of one field, for a reason
// that does not have its value. A client that checks a field itself fails in the
// same way. Without a reason, there is no error.
func InvalidField(location string, reason error) error {
	if reason == nil {
		return nil
	}
	return invalidRequest.inField(location, reason)
}

// inField is how the API says that an operation failed because of what one field asks
// for, and why, without the value of the field.
func (f failure) inField(location string, why error) *Error {
	answer := f.answer(why)
	answer.Errors = []FieldError{{Location: location, Message: why.Error()}}
	return answer
}

// withCode gives an error that Huma found the format of the others, without the
// values that Huma repeats.
func withCode(_ huma.Context, _ string, body any) (any, error) {
	found, ok := body.(*huma.ErrorModel)
	if !ok {
		return body, nil
	}
	for _, f := range []failure{malformedRequest, requestTimeout, requestTooLarge, unsupportedMediaType} {
		if found.Status == f.status {
			return f.answer(found), nil
		}
	}
	reasons := make([]FieldError, 0, len(found.Errors))
	for _, detail := range found.Errors {
		reasons = append(reasons, FieldError{Location: detail.Location, Message: reasonOf(detail)})
	}
	if found.Status != invalidRequest.status {
		return internalError(fmt.Errorf("%s: %v", found.Detail, reasons)), nil
	}
	refused := invalidRequest.answer(found)
	refused.Errors = reasons
	return refused, nil
}

// reasonOf says what is wrong with a field, without its value.
func reasonOf(found *huma.ErrorDetail) string {
	const unknownParameter = "unknown query parameter" // as Huma says it
	switch found.Message {
	case validation.MsgUnexpectedProperty, unknownParameter:
		return "the API does not know this field"
	}
	if _, isText := found.Value.(string); isText && found.Location == "body" {
		// Reading the JSON failed, and its error can have any part of it.
		return "something in it is not of the type or the size that the API takes"
	}
	// These messages of Huma end with an error that repeats the value.
	for _, format := range []string{
		validation.MsgExpectedDuration, validation.MsgExpectedRFC3986URI, validation.MsgExpectedRFC4122UUID,
		validation.MsgExpectedRFC5322Email, validation.MsgExpectedRegexp, "invalid value: %v",
	} {
		reason := strings.TrimSuffix(format, ": %v")
		if strings.HasPrefix(found.Message, reason+": ") {
			return reason
		}
	}
	return found.Message
}

// refuseBody refuses a request with a body for an operation that takes none.
// Otherwise, the caller would believe that what is in it was done.
func refuseBody(ctx huma.Context, next func(huma.Context)) {
	request, w := humago.Unwrap(ctx)
	if request.ContentLength == 0 {
		next(ctx)
		return
	}
	refused := invalidRequest.answer(nil)
	refused.Errors = []FieldError{{Location: "body", Message: "this operation takes no body"}}
	writeError(w, refused)
}

// withCodes gives the errors about paths and methods the format of the others.
// http.ServeMux writes them as text.
func withCodes(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler, pattern := mux.Handler(r)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		found := unmatched{header: w.Header()} // which gets the methods that the path has
		handler.ServeHTTP(&found, r)
		switch found.status {
		case http.StatusNotFound:
			writeError(w, pathNotFound.answer(nil))
		case http.StatusMethodNotAllowed:
			writeError(w, methodNotAllowed.answer(nil))
		default: // it leads to the same path, written in another way
			mux.ServeHTTP(w, r)
		}
	})
}

// unmatched learns how http.ServeMux answers a request that matches no pattern,
// without sending it.
type unmatched struct {
	header http.Header
	status int
}

func (u *unmatched) Header() http.Header            { return u.header }
func (u *unmatched) WriteHeader(status int)         { u.status = status }
func (u *unmatched) Write(text []byte) (int, error) { return len(text), nil }

func writeError(w http.ResponseWriter, err *Error) {
	maps.Copy(w.Header(), err.GetHeaders())
	w.Header().Set("Content-Type", problemType)
	w.WriteHeader(err.Status)
	_ = json.NewEncoder(w).Encode(err) //nolint:errcheck // it fails when the client left, and nobody is there to tell
}

// describe says in the OpenAPI document how an operation can fail: which codes
// come with each status.
func describe(failures []failure, registry huma.Registry) map[string]*huma.Response {
	codes := map[int][]any{}
	for _, f := range failures {
		if !slices.Contains(codes[f.status], any(string(f.code))) { // two failures can have the same one
			codes[f.status] = append(codes[f.status], string(f.code))
		}
	}
	schema := registry.Schema(reflect.TypeFor[Error](), true, "Error")
	responses := map[string]*huma.Response{}
	for status, codes := range codes {
		oneOf := &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{
			"code": {Type: huma.TypeString, Enum: codes},
		}}
		responses[strconv.Itoa(status)] = &huma.Response{
			Description: http.StatusText(status),
			Content:     map[string]*huma.MediaType{problemType: {Schema: &huma.Schema{AllOf: []*huma.Schema{schema, oneOf}}}},
		}
	}
	return responses
}

// failuresOf returns every way in which an operation can fail: the ones that it
// names, and the ones that it shares with others.
func failuresOf(named []failure, takesBody bool) []failure {
	shared := []failure{unauthenticated, invalidRequest, internal}
	if takesBody {
		shared = append(shared, malformedRequest, requestTimeout, requestTooLarge, unsupportedMediaType)
	}
	return slices.Concat(named, shared)
}

// printable replaces the characters that could take control of a terminal. A
// caller chooses the name of a field that the API does not know.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if strconv.IsPrint(r) {
			return r
		}
		return '\uFFFD'
	}, text)
}
