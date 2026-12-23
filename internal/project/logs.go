package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// ErrRevisionNotFound means that an app has no revision with a number.
var ErrRevisionNotFound = errors.New("the app has no revision with this number")

// ErrNoConfiguration means that no line is of an operation, because the app went on with
// the configuration that it had.
var ErrNoConfiguration = errors.New("this operation gave the app no configuration, so it has no lines of its own. Read the log without an operation")

// LogSource says which part of the log of an app to read. The zero value is for all of
// it.
type LogSource struct {
	Revision int64 // only what the app wrote with this revision, unless it is 0
	// Operation is the ID of one that gave the app a configuration or that ran the job,
	// for only what the app wrote because of it. It is empty if there is a revision.
	Operation string
}

// LogQuery says which lines of the log of an app to read, as app.LogQuery does.
type LogQuery struct {
	LogSource
	Since  time.Time
	Before app.LogPosition
	Lines  int
}

// Logs returns lines of the log of an app of the project with a name, which only its
// machine has. It returns access.ErrProjectNotFound if there is no such project that
// the access token covers, ErrAppNotFound if the project has no such app,
// ErrRevisionNotFound or ErrOperationNotFound if the app has none like that,
// ErrNoConfiguration if no line can be of the operation, ErrMachineOffline if the
// machine is not connected, and app.ErrLogsUnreadable if the machine cannot read what
// its apps wrote.
func (m *Manager) Logs(ctx context.Context, by access.Identity, project, name string, query LogQuery) (app.Logs, error) {
	found, source, err := m.sourceOf(ctx, by, project, name, query.LogSource)
	if err != nil {
		return app.Logs{}, err
	}
	agent, err := m.agents.Of(found.Machine.Fingerprint)
	if err != nil {
		return app.Logs{}, logFailure(err)
	}
	logs, err := agent.Logs(ctx, app.LogQuery{
		LogSource: source, Since: query.Since, Before: query.Before, Lines: query.Lines,
	})
	if err != nil {
		return app.Logs{}, logFailure(err)
	}
	return logs, nil
}

// sourceOf finds an app, and what the machine calls the part of its log that a caller
// wants.
func (m *Manager) sourceOf(ctx context.Context, by access.Identity, project, name string, wanted LogSource) (store.App, app.LogSource, error) {
	found, err := m.find(ctx, by, access.ActionReadLogs, project, name)
	if err != nil {
		return store.App{}, app.LogSource{}, err
	}
	source := app.LogSource{App: found.ID}
	switch {
	case wanted.Revision != 0:
		source.Operations, err = m.control.View(by).OperationsOfRevision(ctx, found.ID, wanted.Revision, app.MaxLogOperations-1)
		if errors.Is(err, store.ErrNotFound) {
			err = ErrRevisionNotFound
		}
	case wanted.Operation != "":
		var operation Operation
		operation, err = m.control.View(by).Operation(ctx, wanted.Operation)
		if errors.Is(err, store.ErrNotFound) || err == nil && operation.App.ID != found.ID {
			err = m.control.NotFound(ctx, by, access.ActionReadLogs, wanted.Operation, ErrOperationNotFound)
		}
		if err == nil && operation.Document == nil && operation.Action != app.Run {
			err = ErrNoConfiguration
		}
		source.Operations = []string{wanted.Operation}
	}
	if err != nil {
		return store.App{}, app.LogSource{}, err
	}
	return found, source, nil
}

// maxFollowers is how many logs the server follows at the same time. Each one takes
// memory of the server, about 350 KB if its caller is slow, and a program that runs on
// the machine.
const maxFollowers = 10

// ErrTooManyFollowers means that the server follows as many logs as it can.
var ErrTooManyFollowers = fmt.Errorf("the server follows %d logs already, which is its limit. Stop following another one, or read the log without following it", maxFollowers)

// followers are the logs that someone follows at this moment.
type followers struct {
	mu        sync.Mutex
	following map[*follower]struct{}
}

type follower struct {
	app string // its ID
	end context.CancelCauseFunc
}

// add holds a follower until leave is called. It returns ErrTooManyFollowers if there are
// as many as there can be.
func (f *followers) add(added *follower) (leave func(), err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.following) >= maxFollowers {
		return nil, ErrTooManyFollowers
	}
	f.following[added] = struct{}{}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.following, added)
	}, nil
}

// endOf ends the followers of apps that were removed.
func (f *followers) endOf(apps []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for one := range f.following {
		if slices.Contains(apps, one.app) {
			one.end(appRemovedError{})
		}
	}
}

// appRemovedError is an ErrAppNotFound that says why following a log ends.
type appRemovedError struct{}

func (appRemovedError) Error() string { return "the app was removed, so it writes nothing else" }

// Is reports whether target is ErrAppNotFound.
func (appRemovedError) Is(target error) bool { return target == ErrAppNotFound }

// FollowLogs begins to follow the log of an app: the lines after a position, or from
// now on without one. It fails as Logs does, or with ErrTooManyFollowers. So does the
// stream, which ends with ErrAppNotFound once the app is removed, and also with
// access.ErrUnauthenticated once the access token is revoked, and with
// access.ErrStopping. The caller closes it.
func (m *Manager) FollowLogs(ctx context.Context, by access.Identity, project, name string, wanted LogSource, after app.LogPosition) (LogStream, error) {
	found, source, err := m.sourceOf(ctx, by, project, name, wanted)
	if err != nil {
		return nil, err
	}
	agent, err := m.agents.Of(found.Machine.Fingerprint)
	if err != nil {
		return nil, logFailure(err)
	}
	following, end := context.WithCancelCause(ctx)
	leave, err := m.followers.add(&follower{app: found.ID, end: end})
	if err != nil {
		end(nil)
		return nil, err
	}
	valid, release, err := m.control.WhileValid(following, by, access.ActionReadLogs, app.FullName(project, name))
	if err != nil {
		leave()
		end(nil)
		return nil, err
	}
	followed := followedLog{
		reason: func(err error) error {
			if valid.Err() != nil {
				return context.Cause(valid)
			}
			return logFailure(err)
		},
		release: func() { release(); leave(); end(nil) },
	}
	// From here on, removing the app ends this, so only what happened before is left to
	// find out.
	if now, err := m.find(ctx, by, access.ActionReadLogs, project, name); err != nil || now.ID != found.ID {
		followed.release()
		return nil, cmp.Or(err, ErrAppNotFound)
	}
	if followed.LogStream, err = agent.FollowLogs(valid, source, after); err != nil {
		err = followed.reason(err)
		followed.release()
		return nil, err
	}
	return followed, nil
}

// followedLog is a log that goes on for as long as the caller may read it.
type followedLog struct {
	LogStream
	reason  func(error) error // says why the stream ended
	release func()
}

func (f followedLog) Next() (line app.LogLine, more bool, err error) {
	line, more, err = f.LogStream.Next()
	if err != nil {
		return app.LogLine{}, false, f.reason(err)
	}
	return line, more, nil
}

func (f followedLog) Close() {
	f.LogStream.Close()
	f.release()
}

// logFailure is why a machine did not give a log, for a caller.
func logFailure(err error) error {
	if errors.Is(err, ErrMachineOffline) {
		return logOfflineError{}
	}
	return err
}

// logOfflineError is an ErrMachineOffline that says what it means for a log.
type logOfflineError struct{}

func (logOfflineError) Error() string { return "the machine is offline, and only it has the log" }

// Is reports whether target is ErrMachineOffline.
func (logOfflineError) Is(target error) bool { return target == ErrMachineOffline }
