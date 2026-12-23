package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// ErrRevisionNotFound means that an app has no revision with a number.
var ErrRevisionNotFound = errors.New("the app has no revision with this number")

// LogQuery says which lines of the log of an app to read.
type LogQuery struct {
	app.LogQuery       // without the app
	Revision     int64 // only what the app wrote with this revision, or 0. Then there is no operation
}

// Logs returns lines of the log of an app of the project with a name, which only its
// machine has. It returns access.ErrProjectNotFound if there is no such project that
// the access token covers, ErrAppNotFound if the project has no such app,
// ErrRevisionNotFound or ErrOperationNotFound if the app has none like that,
// ErrMachineOffline if the machine is not connected, and app.ErrLogsUnreadable if the
// machine cannot read what its apps wrote.
func (m *Manager) Logs(ctx context.Context, by access.Identity, project, name string, query LogQuery) (app.Logs, error) {
	found, source, err := m.sourceOf(ctx, by, project, name, query.Revision, query.Operation)
	if err != nil {
		return app.Logs{}, err
	}
	query.LogSource = source
	logs, err := m.agents.Logs(ctx, found.Machine.Fingerprint, query.LogQuery)
	if errors.Is(err, ErrMachineOffline) {
		return app.Logs{}, logOfflineError{}
	}
	return logs, err
}

// sourceOf finds an app, and which part of its log a caller wants: what it wrote with a
// revision, or with the configuration that an operation gave to it, or everything.
func (m *Manager) sourceOf(ctx context.Context, by access.Identity, project, name string, revision int64, operation string) (store.App, app.LogSource, error) {
	found, err := m.find(ctx, by, access.ActionReadLogs, project, name)
	if err != nil {
		return store.App{}, app.LogSource{}, err
	}
	switch {
	case revision != 0:
		operation, err = m.control.View(by).OperationOfRevision(ctx, found.ID, revision)
		if errors.Is(err, store.ErrNotFound) {
			err = ErrRevisionNotFound
		}
	case operation != "":
		var of Operation
		of, err = m.control.View(by).Operation(ctx, operation)
		if errors.Is(err, store.ErrNotFound) || err == nil && of.App.ID != found.ID {
			err = m.control.NotFound(ctx, by, access.ActionReadLogs, operation, ErrOperationNotFound)
		}
	}
	if err != nil {
		return store.App{}, app.LogSource{}, err
	}
	return found, app.LogSource{App: found.ID, Operation: operation}, nil
}

// logOfflineError is an ErrMachineOffline that says what it means for a log.
type logOfflineError struct{}

func (logOfflineError) Error() string { return "the machine is offline, and only it has the log" }

// Is reports whether target is ErrMachineOffline.
func (logOfflineError) Is(target error) bool { return target == ErrMachineOffline }
