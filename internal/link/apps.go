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
	// does nothing more if the order began already.
	Allow(operation string) error
	// Progress returns how far an operation is. If it has nothing after the first
	// steps that were seen already, it waits a while for something new.
	Progress(ctx context.Context, operation string, seen int) (app.Progress, error)
	// Confirm says that the server has the result of an operation.
	Confirm(operation string) error
	// UsedPorts returns which of these ports of app.Loopback something of the machine
	// has now.
	UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error)
	// States returns the state of each app that did not end.
	States(ctx context.Context) (app.States, error)
}

// ErrUnknownOperation means that an agent has no record of an operation. That never
// proves that nothing happened.
var ErrUnknownOperation = errors.New("the agent does not know this operation")

const (
	operationPath = operationsPath + "/{operation}"
	allowPath     = operationPath + "/permission"
	seenParameter = "seen"
	portParameter = "port"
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
		// An option that this agent does not know could change what the others mean, so
		// it is refused, and not ignored.
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxAnswer))
		decoder.DisallowUnknownFields()
		var order app.Order
		if err := decoder.Decode(&order); err != nil || order.Operation != r.PathValue("operation") {
			slog.Error("the server sent an order that this agent does not understand. A newer version of Nori may")
			http.Error(w, "the order is not clear", http.StatusBadRequest)
			return
		}
		done(w, apps.Accept(order))
	})
	mux.HandleFunc("PUT "+allowPath, func(w http.ResponseWriter, r *http.Request) {
		done(w, apps.Allow(r.PathValue("operation")))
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
	mux.HandleFunc("GET "+portsPath, func(w http.ResponseWriter, r *http.Request) {
		var ports []int
		for _, text := range r.URL.Query()[portParameter] {
			port, err := strconv.ParseUint(text, 10, 16)
			if err != nil {
				http.Error(w, "one of the ports is not clear", http.StatusBadRequest)
				return
			}
			ports = append(ports, int(port))
		}
		answer(w, r, func(ctx context.Context) ([]app.UsedPort, error) { return apps.UsedPorts(ctx, ports) })
	})
	mux.HandleFunc("GET "+appsPath, func(w http.ResponseWriter, r *http.Request) { answer(w, r, apps.States) })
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

// Allow lets the agent carry out an order that it accepted. After an error, the
// agent may do it or not.
func (a *Agent) Allow(ctx context.Context, operation string) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathOf(operation)+"/permission", struct{}{})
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

// UsedPorts asks the agent which of these ports something of its machine has now. The
// answer is safe to show, even if someone else controls the machine.
func (a *Agent) UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error) {
	asked := url.Values{}
	for _, port := range ports {
		asked.Add(portParameter, strconv.Itoa(port))
	}
	used, err := ask[[]app.UsedPort](ctx, a, portsPath+"?"+asked.Encode())
	if err != nil {
		return nil, err
	}
	for _, port := range used {
		if err := port.Check(); err != nil {
			return nil, err
		}
	}
	return used, nil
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
