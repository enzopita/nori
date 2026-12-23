package project

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Operation is what the server knows of an operation.
type Operation = store.Operation

// ErrOperationNotFound means that no operation has an ID, or that the access token
// does not cover its project. The caller never learns which.
var ErrOperationNotFound = errors.New("there is no operation with this ID, or the access token does not cover its project")

// Agents reaches the agents of the machines, by the fingerprint of the certificate
// of each one. Every method returns ErrMachineOffline if the machine is not
// connected.
type Agents interface {
	// Accept gives an order to the agent, which writes it down and does nothing yet.
	Accept(ctx context.Context, machine trust.Fingerprint, order app.Order) error
	// Allow lets the agent carry out an order that it accepted, and gives it what is
	// confidential for it, which the agent never writes down.
	Allow(ctx context.Context, machine trust.Fingerprint, operation string, confidential app.Confidential) error
	// Progress returns how far the agent is with an operation. It waits a while for
	// news if there is none after the first steps that were seen already.
	Progress(ctx context.Context, machine trust.Fingerprint, operation string, seen int) (app.Progress, error)
	// Confirm tells the agent that the server has the result.
	Confirm(ctx context.Context, machine trust.Fingerprint, operation string) error
	// States returns the state of each app of the machine that did not end.
	States(ctx context.Context, machine trust.Fingerprint) (app.States, error)
	// Logs returns lines of the log of an app of the machine. It returns
	// app.ErrLogsUnreadable if the machine cannot read them.
	Logs(ctx context.Context, machine trust.Fingerprint, query app.LogQuery) (app.Logs, error)
	// FollowLogs begins to follow the log of an app of the machine after a position, or
	// from now on without one. It fails as Logs does, and so does the stream. The caller
	// closes it.
	FollowLogs(ctx context.Context, machine trust.Fingerprint, source app.LogSource, after app.LogPosition) (LogStream, error)
}

// LogStream gives the lines of a log as an app writes them.
type LogStream interface {
	// Next waits for the next line, and says whether something after it is here already.
	// It always fails in the end, because an app can always write more.
	Next() (line app.LogLine, more bool, err error)
	Close()
}

// Operation describes the operation with an ID. It returns ErrOperationNotFound if
// there is none that the access token covers.
func (m *Manager) Operation(ctx context.Context, by access.Identity, id string) (Operation, error) {
	found, err := m.control.View(by).Operation(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return Operation{}, m.control.NotFound(ctx, by, access.ActionReadOperation, id, ErrOperationNotFound)
	}
	return found, err
}

// Resume goes on with the operations that did not end when the server stopped.
func (m *Manager) Resume(ctx context.Context) error {
	unfinished, err := m.control.UnfinishedOperations(ctx)
	if err != nil {
		return err
	}
	for i := range unfinished {
		if err := m.work.Go(func(ctx context.Context) { m.resume(ctx, unfinished[i]) }); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) resume(ctx context.Context, operation Operation) {
	if operation.Allowed {
		m.follow(ctx, operation)
		return
	}
	// The machine never got permission to change anything, and never will.
	m.end(ctx, operation, app.Outcome{Result: app.Failed, Reason: "the server stopped before the machine could begin, and nothing changed"})
}

// carryOut makes the machine of an operation do it, and records how it ends. The
// machine changes nothing before it wrote the order down and the server recorded
// that it can go on. So until then, whatever fails is known to have changed nothing.
func (m *Manager) carryOut(ctx context.Context, operation Operation) {
	machine := operation.App.Machine
	order := app.Order{Operation: operation.ID, Action: operation.Action, App: operation.App.App, Document: operation.Document}
	if err := m.agents.Accept(ctx, machine.Fingerprint, order); err != nil {
		if ctx.Err() != nil {
			return // the server ends the operation when it starts again
		}
		slog.Error("a machine did not accept an operation", "machine", machine.Name, "operation", operation.ID, "error", err)
		m.end(ctx, operation, app.Outcome{Result: app.Failed, Reason: "the machine did not accept the operation, and nothing changed. The logs of the server and of the agent say why"})
		return
	}
	var confidential app.Confidential
	err := m.control.ChangeOperation(ctx, operation.ID, func(change *store.OperationChange) (err error) {
		if confidential, err = confidentialFor(ctx, change); err != nil {
			return err
		}
		return change.Allow(ctx)
	})
	if err != nil {
		if ctx.Err() != nil {
			return // as above
		}
		slog.Error("could not let a machine begin an operation", "machine", machine.Name, "operation", operation.ID, "error", err)
		m.end(ctx, operation, app.Outcome{Result: app.Failed, Reason: "the server could not let the machine begin, and nothing changed. The log of the server says why"})
		return
	}
	if err := m.agents.Allow(ctx, machine.Fingerprint, operation.ID, confidential); err != nil && ctx.Err() == nil {
		// The machine may know that it can go on, so only it can say what happened.
		slog.Error("a machine may not know that it can go on with an operation", "machine", machine.Name, "operation", operation.ID, "error", err)
	}
	m.follow(ctx, operation)
}

// confidentialFor returns what the machine of an operation needs for it, and nobody may
// see. It is what the project has at this moment.
func confidentialFor(ctx context.Context, change *store.OperationChange) (app.Confidential, error) {
	if !change.Operation.Action.Downloads() {
		return app.Confidential{}, nil
	}
	registry, err := app.RegistryOf(change.Operation.Document.Image)
	if err != nil {
		return app.Confidential{}, err
	}
	credential, err := change.RegistryCredential(ctx, registry)
	if errors.Is(err, store.ErrNotFound) {
		return app.Confidential{}, nil // the image can be public
	}
	if err != nil {
		return app.Confidential{}, err
	}
	return app.Confidential{Registry: &credential}, nil
}

const (
	// retryInterval is how long the server waits before it asks again a machine that
	// did not answer.
	retryInterval = time.Second
	// shortestInterval is how long it waits after an answer without news. An agent
	// takes seconds to give one, but someone else can control its machine.
	shortestInterval = 50 * time.Millisecond
)

// follow records what the machine says of an operation until it ends. While the
// machine does not answer, nobody knows how the operation goes, so it does not end.
func (m *Manager) follow(ctx context.Context, operation Operation) {
	machine, seen := operation.App.Machine, len(operation.Steps)
	complained := false // the log says once that the machine does not answer
	for ctx.Err() == nil {
		progress, err := m.agents.Progress(ctx, machine.Fingerprint, operation.ID, seen)
		if err != nil {
			if !complained && ctx.Err() == nil {
				slog.Error("a machine does not say how an operation goes", "machine", machine.Name, "operation", operation.ID, "error", err)
				complained = true
			}
			wait(ctx, retryInterval)
			continue
		}
		complained = false
		if len(progress.Steps) <= seen && progress.Outcome == nil {
			wait(ctx, shortestInterval)
			continue
		}
		if len(progress.Steps) > seen {
			begun := progress.Steps[seen:]
			if err := m.control.ChangeOperation(ctx, operation.ID, func(change *store.OperationChange) error { return change.Begin(ctx, begun...) }); err != nil {
				logUnrecorded(ctx, operation, err)
				return
			}
			seen = len(progress.Steps)
		}
		if progress.Outcome == nil {
			continue
		}
		if !m.end(ctx, operation, *progress.Outcome) {
			return // the agent offers the result again when the server starts again
		}
		if err := m.agents.Confirm(ctx, machine.Fingerprint, operation.ID); err != nil && ctx.Err() == nil {
			slog.Error("could not tell a machine that the server has the result of an operation",
				"machine", machine.Name, "operation", operation.ID, "error", err)
		}
		return
	}
}

// wait waits for a while, or until ctx is done.
func wait(ctx context.Context, interval time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(interval):
	}
}

// end records how an operation ended, with what it leaves of the app, and reports
// whether it could.
func (m *Manager) end(ctx context.Context, operation Operation, outcome app.Outcome) bool {
	err := m.control.ChangeOperation(ctx, operation.ID, func(change *store.OperationChange) error {
		if err := settle(ctx, change, outcome); err != nil {
			return err
		}
		return change.End(ctx, outcome.Result, outcome.Reason)
	})
	if err != nil {
		logUnrecorded(ctx, operation, err)
	}
	return err == nil
}

// settle changes what the server keeps of the app to what an operation left. Each
// action decides here what its outcomes mean.
func settle(ctx context.Context, change *store.OperationChange, outcome app.Outcome) error {
	switch action := change.Operation.Action; action {
	case app.Create:
		if !outcome.Applied {
			return change.RemoveApp(ctx) // it never existed on the machine
		}
		return change.AddRevision(ctx, outcome.Image, outcome.Result == app.Succeeded)
	default:
		return errors.New("nobody knows what the action of the operation leaves")
	}
}

func logUnrecorded(ctx context.Context, operation Operation, err error) {
	if ctx.Err() == nil {
		slog.Error("could not record how an operation goes", "operation", operation.ID, "error", err)
	}
}
