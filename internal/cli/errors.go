package cli

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/spf13/pflag"

	"github.com/enzopita/nori/internal/agent"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/trust"
)

// exitCode returns the exit code of a command that failed with a code, which is
// one of the API or one of codeOf.
func exitCode(code api.Code) int {
	switch code {
	case "unauthenticated", "not-signed-in", "access-token-in-journal", "not-joined", "machine-refused", "machine-not-accepted":
		return exitUnauthenticated
	case "server-untrusted":
		return exitUntrusted
	case "permission-denied":
		return exitDenied
	case "machine-not-ready":
		return exitNotReady
	case "undone", "failed", "cancelled", "abandoned":
		return exitNotDone
	case "revision-changed", "operation-running", "drift", "app-outdated", "plan-changed", "in-use", "refusal-changed", "project-partly-removed", "too-late-to-cancel":
		return exitConflict
	case "machine-offline":
		return exitOffline
	case "unknown", "running", "answer-lost":
		return exitNotKnown
	default:
		return exitFailure
	}
}

// codeOf returns the code of an error that is not of the API. Where the API can
// find the same failure, it has the same code.
func codeOf(err error) api.Code {
	if _, ok := errors.AsType[usageError](err); ok {
		return "invalid-command"
	}
	for _, known := range []struct {
		err  error
		code api.Code
	}{
		{errNotSignedIn, "not-signed-in"},
		{errNoToken, "unauthenticated"},
		{trust.ErrNotCredential, "unauthenticated"},
		{errTokenInJournal, "access-token-in-journal"},
		{agent.ErrNotJoined, "not-joined"},
		{agent.ErrRefused, "machine-refused"},
		{agent.ErrNotAccepted, "machine-not-accepted"},
		{errMachineNotFound, "machine-not-found"},
		{errNothingToAccept, "machine-not-refused"},
		{errNeedsYes, "confirmation-needed"},
		{errNotConfirmed, "not-confirmed"},
		{errImportStopped, "import-stopped"},
		{errMissingValues, "missing-values"},
		{trust.ErrUntrustedServer, "server-untrusted"},
		{errNotReady, "machine-not-ready"},
		{errTokenLost, "token-lost"},
		{errSecretLost, "secret-lost"},
		{errOutputNotRead, "too-slow"}, // as the server says it if it still can
		{client.ErrAnswerLost, "answer-lost"},
		{client.ErrUnreachable, "server-unreachable"},
		{client.ErrUnexpectedAnswer, "unexpected-answer"},
	} {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	return "failure"
}

// shownError is an error as a tool reads it. One of the API also has the fields
// that it has there.
type shownError struct {
	Text      string   `json:"error"` // what a person reads
	Code      api.Code `json:"code"`
	Operation string   `json:"operation,omitempty"` // ID of the one that the error is about
	// RequestKey is the one with which the same command says what it did.
	RequestKey string `json:"request_key,omitempty"`
	*api.Error
}

func show(err error) shownError {
	if refused, ok := errors.AsType[*api.Error](err); ok {
		return shownError{Text: err.Error(), Code: refused.Code, Operation: refused.Operation, Error: refused}
	}
	if e, ok := errors.AsType[operationError](err); ok {
		return shownError{Text: err.Error(), Code: e.code, Operation: e.id}
	}
	if e, ok := errors.AsType[lostAnswerError](err); ok {
		return shownError{Text: err.Error(), Code: codeOf(err), RequestKey: e.key}
	}
	return shownError{Text: err.Error(), Code: codeOf(err)}
}

// usageError is a mistake in how nori was called, which it finds before it does
// anything. It never has a value that it was given, because an access token or a
// password can be in the wrong place.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// unknownCommand is how Cobra starts to say that a command does not exist, with
// what was typed.
var unknownCommand = regexp.MustCompile(`^unknown command "(?:[^"\\]|\\.)*"`)

// withoutValue returns an error of Cobra without the values that it repeats.
func withoutValue(err error) error {
	if e, ok := errors.AsType[*pflag.InvalidValueError](err); ok {
		return fmt.Errorf("the value of --%s is not valid: it needs to be of the type %s", e.GetFlag().Name, e.GetFlag().Value.Type())
	}
	if e, ok := errors.AsType[*pflag.NotExistError](err); ok && e.GetSpecifiedShortnames() != "" {
		return fmt.Errorf("unknown flag: %q", "-"+e.GetSpecifiedName()) // the value can follow it
	}
	if _, ok := errors.AsType[*pflag.InvalidSyntaxError](err); ok {
		return errors.New("a flag has no name: write it as --name value")
	}
	return errors.New(unknownCommand.ReplaceAllLiteralString(err.Error(), "unknown command"))
}
