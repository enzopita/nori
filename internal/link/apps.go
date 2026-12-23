package link

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/enzopita/nori/internal/app"
)

// Apps is what an agent does to the apps of its machine. The server asks for it
// over any connection, also a later one than the one that brought the operation.
type Apps interface {
	// Accept writes an order down, and does nothing yet. It does nothing more if the
	// agent has the same one already. It fails if the machine cannot do what it says.
	Accept(order app.Order) error
	// Allow begins an order that was accepted, once the permission is written down. It
	// does nothing more if the order began already. What is confidential is for this
	// order alone, and the agent never writes it down.
	Allow(operation string, confidential app.Confidential) error
	// Progress returns how far an operation is. If it has nothing after the first
	// steps that were seen already, it waits a while for something new.
	Progress(ctx context.Context, operation string, seen int) (app.Progress, error)
	// Confirm says that the server has the result of an operation.
	Confirm(operation string) error
	// States returns the state of each app that did not end.
	States(ctx context.Context) (app.States, error)
	// Logs returns the newest lines that a query allows, or app.ErrLogsUnreadable.
	Logs(ctx context.Context, query app.LogQuery) (app.Logs, error)
	// FollowLogs gives what an app writes after a position to each, until ctx is done
	// or one of the functions fails. Without a position, it begins now. It calls pause
	// once it began, and then whenever it has nothing else to give yet. Before that, it
	// can fail with app.ErrLogsUnreadable.
	FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition, each func(app.LogLine) error, pause func() error) error
}

// ErrUnknownOperation means that an agent has no record of an operation. That never
// proves that nothing happened.
var ErrUnknownOperation = errors.New("the agent does not know this operation")

const (
	operationPath = operationsPath + "/{operation}"
	allowPath     = operationPath + "/permission"
	seenParameter = "seen"
)

// offerApps answers what the server asks about apps.
func offerApps(mux *http.ServeMux, apps Apps) {
	done := func(w http.ResponseWriter, err error) {
		if err != nil {
			answerOperationFailure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("PUT "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		order, err := readKnown[app.Order](r.Body)
		if err != nil || order.Operation != r.PathValue("operation") {
			slog.Error("the server sent an order that this agent does not understand. A newer version of Nori may")
			http.Error(w, "the order is not clear", http.StatusBadRequest)
			return
		}
		done(w, apps.Accept(order))
	})
	mux.HandleFunc("PUT "+allowPath, func(w http.ResponseWriter, r *http.Request) {
		confidential, err := readKnown[app.Confidential](r.Body)
		if err != nil {
			// The error can have a part of what is confidential, so the log does not have it.
			slog.Error("the server sent what an operation needs in a way that this agent does not understand. A newer version of Nori may")
			http.Error(w, "what the operation needs is not clear", http.StatusBadRequest)
			return
		}
		done(w, apps.Allow(r.PathValue("operation"), confidential))
	})
	mux.HandleFunc("DELETE "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		done(w, apps.Confirm(r.PathValue("operation")))
	})
	mux.HandleFunc("GET "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		seen, err := strconv.Atoi(r.URL.Query().Get(seenParameter))
		if err != nil {
			http.Error(w, "the number of steps is not clear", http.StatusBadRequest)
			return
		}
		progress, err := apps.Progress(r.Context(), r.PathValue("operation"), seen)
		if err != nil {
			answerOperationFailure(w, err)
			return
		}
		answer(w, r, func(context.Context) (app.Progress, error) { return progress, nil })
	})
	mux.HandleFunc("GET "+appsPath, func(w http.ResponseWriter, r *http.Request) { answer(w, r, apps.States) })
	offerLogs(mux, apps)
}

// readKnown is read for what the agent acts on. An option that this agent does not
// know could change what the others mean, so it is refused, and not ignored.
func readKnown[T any](body io.Reader) (T, error) {
	decoder := json.NewDecoder(io.LimitReader(body, maxAnswer))
	decoder.DisallowUnknownFields()
	var value, nothing T
	if err := decoder.Decode(&value); err != nil {
		return nothing, err
	}
	return value, nil
}

func answerOperationFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrUnknownOperation) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	answerFailure(w, err)
}

// Accept gives an order to the agent. The agent wrote it down if this returns no
// error, and otherwise may have or not. Either way, it does nothing before Allow.
func (a *Agent) Accept(ctx context.Context, order app.Order) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathOf(order.Operation), order)
}

// Allow lets the agent carry out an order that it accepted, and gives it what is
// confidential for it. After an error, the agent may do it or not.
func (a *Agent) Allow(ctx context.Context, operation string, confidential app.Confidential) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathOf(operation)+"/permission", confidential)
}

// Progress asks the agent how far an operation is, as Apps says. The answer is safe
// to keep and to show, even if someone else controls the machine.
func (a *Agent) Progress(ctx context.Context, operation string, seen int) (app.Progress, error) {
	progress, err := ask[app.Progress](ctx, a, pathOf(operation)+"?"+seenParameter+"="+strconv.Itoa(seen))
	if err != nil {
		return app.Progress{}, err
	}
	if err := progress.Check(); err != nil {
		return app.Progress{}, err
	}
	return progress, nil
}

// Confirm tells the agent that the server has the result of an operation.
func (a *Agent) Confirm(ctx context.Context, operation string) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodDelete, pathOf(operation), struct{}{})
}

// States asks the agent for the state of each app that did not end. The answer is
// safe to show, even if someone else controls the machine.
func (a *Agent) States(ctx context.Context) (app.States, error) {
	states, err := ask[app.States](ctx, a, appsPath)
	if err != nil {
		return nil, err
	}
	if err := states.Check(); err != nil {
		return nil, err
	}
	return states, nil
}

func pathOf(operation string) string { return operationsPath + "/" + url.PathEscape(operation) }
