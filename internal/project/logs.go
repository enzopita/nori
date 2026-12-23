package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
)

// Logs returns lines of the log of an app of the project with a name, which only its
// machine has. It returns access.ErrProjectNotFound if there is no such project that
// the access token covers, ErrAppNotFound if the project has no such app,
// ErrMachineOffline if the machine is not connected, and app.ErrLogsUnreadable if the
// machine cannot read what its apps wrote.
func (m *Manager) Logs(ctx context.Context, by access.Identity, project, name string, query app.LogQuery) (app.Logs, error) {
	found, err := m.find(ctx, by, access.ActionReadLogs, project, name)
	if err != nil {
		return app.Logs{}, err
	}
	query.App = found.ID
	logs, err := m.agents.Logs(ctx, found.Machine.Fingerprint, query)
	if errors.Is(err, ErrMachineOffline) {
		return app.Logs{}, logOfflineError{}
	}
	return logs, err
}

// logOfflineError is an ErrMachineOffline that says what it means for a log.
type logOfflineError struct{}

func (logOfflineError) Error() string { return "the machine is offline, and only it has the log" }

// Is reports whether target is ErrMachineOffline.
func (logOfflineError) Is(target error) bool { return target == ErrMachineOffline }
