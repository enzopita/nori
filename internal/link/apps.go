package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// Apps is what an agent does to the apps of its machine. The server calls it over
// any connection, also a later one than the one that brought the operation.
//
// An operation goes like this, so that both sides know what happened whatever fails
// in between:
//
//  1. The server calls Accept. The agent writes the order down, and changes nothing.
//  2. The server records that the machine can begin, and only then calls Allow. The
//     agent writes that down, and only then begins. So if the server did not record
//     it, nothing changed on the machine, and nothing will.
//  3. The agent finishes the operation, also without the connection and the server.
//     Progress says how far it is. If the machine could have the image of the app already,
//     and the project has a credential for its registry, Allow said only that. An agent
//     that has to download the image then waits until the server, which learns that from
//     Progress, calls Allow again with the credential.
//  4. The server records the result, and only then calls Close. Until then, the agent
//     keeps the result, and gives it again. So the server also ends an operation whose
//     result it cannot accept, without that result.
//
// Each connection begins with Machine.Kept. If the agent did not write down that it can begin
// an operation that the server let it begin, nobody knows what happened: the agent
// is a copy, or it never heard. That is also so if the server knows of a step that the
// agent does not. The server then refuses the agent. Otherwise it calls Allow
// again for each operation that still counts, and Close for the others. Before it calls
// Allow for one that someone cancelled meanwhile, it calls Cancel, and StopJob for one
// whose job someone stopped. An operation that the agent stopped in the middle of goes on
// only after that. The exceptions are one that had stopped the container of an app to
// replace it and one whose job began, as the machine still shows: if the agent cannot
// connect, neither waits for the server.
type Apps interface {
	// Accept writes an order down, and does nothing yet. It does nothing more if the
	// agent has the same one already. It fails if the machine cannot do what it says,
	// and if the operation was closed without a result.
	Accept(order app.Order) error
	// Allow begins an order that was accepted, once the permission is written down. If
	// the agent has the permission already, it goes on with the operation if it had
	// stopped in the middle. If it had not, it only takes the credential for which the
	// operation waits, if it waits for one. What is confidential is for this order alone,
	// and the agent never writes it down.
	Allow(operation string, confidential app.Confidential) error
	// Cancel writes down that an operation was cancelled, and stops what it is doing. It
	// does nothing if the operation began to replace what runs, or ended. An operation
	// that was cancelled is never carried out: Allow only makes the machine be as it was
	// before, and then the operation ends as app.Cancelled. The app of an import is the
	// exception: it is created anyway, and what did not start yet does not start.
	Cancel(operation string) error
	// StopJob writes down that someone stopped the job that an operation runs, and stops
	// the job. Whatever else the operation does goes on. It does nothing if the operation
	// runs no job, or ended. Cancel does the same once an operation that only runs a job
	// began to run it, and the operation then ends as app.Cancelled.
	StopJob(operation string) error
	// Progress returns how far an operation is. If it has nothing after the first
	// steps that were seen already, it waits a while for something new.
	Progress(ctx context.Context, operation string, seen int) (app.Progress, error)
	// Close says that the server has the result of an operation, or that the operation
	// does not count anymore. The agent never begins it or goes on with it after that,
	// not even if a late copy of the order arrives. It does not stop one that runs.
	Close(operation string) error
	// UsedPorts returns which of these ports of app.Loopback something of the machine
	// has now.
	UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error)
	// States returns the status of each app that did not end for good, or that is not as
	// the server recorded it. It changes nothing.
	States(ctx context.Context, recorded app.Recorded) (app.Statuses, error)
	// Logs returns the newest lines that a query allows, or app.ErrLogsUnreadable.
	Logs(ctx context.Context, query app.LogQuery) (app.Logs, error)
	// FollowLogs gives what an app writes after a position to each, until ctx is done
	// or one of the functions fails. Without a position, it begins now. It calls pause
	// once it began, and then whenever it has nothing else to give yet. Before that, it
	// can fail with app.ErrLogsUnreadable.
	FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition, each func(app.LogLine) error, pause func() error) error
}

const (
	operationPath = operationsPath + "/{operation}"
	allowPath     = operationPath + "/permission"
	cancelPath    = operationPath + "/cancellation"
	stopJobPath   = operationPath + "/job-stop"
	seenParameter = "seen"
	portParameter = "port"
)

// errOnlyChecks is why an agent without Machine.Apps does nothing of what the server asks.
var errOnlyChecks = errors.New("this agent connected only to find out whether the server accepts it")

// offerApps answers what the server asks about apps, until the connection ends.
func offerApps(mux *http.ServeMux, apps Apps, connection *gate) {
	if apps == nil {
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { answerFailure(w, errOnlyChecks) })
		return
	}
	change := func(w http.ResponseWriter, do func() error) {
		if err := connection.pass(do); err != nil {
			answerOperationFailure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("PUT "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		operation := r.PathValue("operation")
		order, err := readKnown[app.Order](r.Body)
		if err != nil {
			answerUnclear(w, "the order of the operation "+operation, err)
			return
		}
		if order.Operation != operation {
			answerUnclear(w, "the order of the operation "+operation, fmt.Errorf("it says that it is of the operation %q", order.Operation))
			return
		}
		change(w, func() error { return apps.Accept(order) })
	})
	mux.HandleFunc("PUT "+allowPath, func(w http.ResponseWriter, r *http.Request) {
		operation := r.PathValue("operation")
		confidential, err := readKnown[app.Confidential](r.Body)
		if err != nil {
			// The error can have a part of what is confidential, so the log does not have it.
			answerUnclear(w, "what the operation "+operation+" needs", errUnreadable)
			return
		}
		change(w, func() error { return apps.Allow(operation, confidential) })
	})
	mux.HandleFunc("PUT "+cancelPath, func(w http.ResponseWriter, r *http.Request) {
		change(w, func() error { return apps.Cancel(r.PathValue("operation")) })
	})
	mux.HandleFunc("PUT "+stopJobPath, func(w http.ResponseWriter, r *http.Request) {
		change(w, func() error { return apps.StopJob(r.PathValue("operation")) })
	})
	mux.HandleFunc("DELETE "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		change(w, func() error { return apps.Close(r.PathValue("operation")) })
	})
	mux.HandleFunc("GET "+operationPath, func(w http.ResponseWriter, r *http.Request) {
		seen, err := strconv.Atoi(r.URL.Query().Get(seenParameter))
		if err != nil {
			answerUnclear(w, "the number of steps", err)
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
				answerUnclear(w, "one of the ports", err)
				return
			}
			ports = append(ports, int(port))
		}
		answer(w, r, func(ctx context.Context) ([]app.UsedPort, error) { return apps.UsedPorts(ctx, ports) })
	})
	mux.HandleFunc("POST "+appsPath, func(w http.ResponseWriter, r *http.Request) {
		recorded, err := readKnown[app.Recorded](r.Body)
		if err != nil {
			answerUnclear(w, "what the server recorded", err)
			return
		}
		answer(w, r, func(ctx context.Context) (app.Statuses, error) { return apps.States(ctx, recorded) })
	})
	offerLogs(mux, apps)
}

// readKnown is read for what the agent acts on. An option that this agent does not
// know could change what the others mean, so it is refused, and not ignored.
func readKnown[T any](body io.Reader) (T, error) {
	decoder := json.NewDecoder(io.LimitReader(body, maxOrder))
	decoder.DisallowUnknownFields()
	var value, nothing T
	if err := decoder.Decode(&value); err != nil {
		return nothing, err
	}
	return value, nil
}

// answerUnclear refuses what the server sent, because of err. The server does not learn why,
// so the log of the agent says it, and err cannot have anything confidential.
func answerUnclear(w http.ResponseWriter, what string, err error) {
	slog.Error("this agent does not understand what the server sent. A newer version of Nori may", "what", what, "error", err)
	http.Error(w, what+" is not clear", http.StatusBadRequest)
}

func answerOperationFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, app.ErrUnknownOperation) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	answerFailure(w, err)
}

// Kept asks the agent which operations it has that the server did not close.
func (a *Agent) Kept(ctx context.Context) (app.Kept, error) {
	kept, err := ask[app.Kept](ctx, a, operationsPath)
	if err != nil {
		return nil, err
	}
	if err := kept.Check(); err != nil {
		return nil, err
	}
	return kept, nil
}

// Accept gives an order to the agent. The agent wrote it down if this returns no
// error, and otherwise may have or not. Either way, it does nothing before Allow.
func (a *Agent) Accept(ctx context.Context, order app.Order) error {
	ctx, cancel := context.WithTimeout(ctx, orderTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathOf(order.Operation), order)
}

// Allow lets the agent carry out an order that it accepted, or go on with it, and gives
// it what is confidential for it. After app.ErrUnknownOperation, the agent does nothing.
// After another error, it may.
func (a *Agent) Allow(ctx context.Context, operation string, confidential app.Confidential) error {
	ctx, cancel := context.WithTimeout(ctx, orderTimeout) // it can have megabytes of secrets
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathAbout(allowPath, operation), confidential)
}

// Cancel tells the agent that someone cancelled an operation. The result says whether it
// was in time.
func (a *Agent) Cancel(ctx context.Context, operation string) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathAbout(cancelPath, operation), struct{}{})
}

// StopJob tells the agent that someone stopped the job that an operation runs. The result
// says whether the job had ended before that.
func (a *Agent) StopJob(ctx context.Context, operation string) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.tell(ctx, http.MethodPut, pathAbout(stopJobPath, operation), struct{}{})
}

// Progress asks the agent how far an operation is, as Apps says. The answer is safe
// to keep and to show, even if someone else controls the machine. If the operation ended,
// and the answer is not safe, this returns app.ErrWrongOutcome.
func (a *Agent) Progress(ctx context.Context, operation string, seen int) (app.Progress, error) {
	progress, err := ask[app.Progress](ctx, a, pathOf(operation)+"?"+seenParameter+"="+strconv.Itoa(seen))
	if errors.Is(err, errUnreadable) { // only a result can be too long to read
		return app.Progress{}, fmt.Errorf("%w: %w", app.ErrWrongOutcome, err)
	}
	if err != nil {
		return app.Progress{}, err
	}
	if err := progress.Check(); err != nil {
		if progress.Outcome != nil {
			err = fmt.Errorf("%w: %w", app.ErrWrongOutcome, err)
		}
		return app.Progress{}, err
	}
	return progress, nil
}

// CloseOperation tells the agent that the server has the result of an operation, or
// that the operation does not count anymore.
func (a *Agent) CloseOperation(ctx context.Context, operation string) error {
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

// States asks the agent for the status of each app that did not end for good, or that is
// not as the server recorded it. The answer is safe to show, even if someone else
// controls the machine.
func (a *Agent) States(ctx context.Context, recorded app.Recorded) (app.Statuses, error) {
	statuses, err := askAbout[app.Statuses](ctx, a, appsPath, recorded)
	if err != nil {
		return nil, err
	}
	if err := statuses.Check(); err != nil {
		return nil, err
	}
	return statuses, nil
}

func pathOf(operation string) string { return pathAbout(operationPath, operation) }

// pathAbout returns a path that the agent offers, such as allowPath, with an ID in the place
// that it has for one.
func pathAbout(path, id string) string {
	before, rest, _ := strings.Cut(path, "{")
	_, after, _ := strings.Cut(rest, "}")
	return before + url.PathEscape(id) + after
}
