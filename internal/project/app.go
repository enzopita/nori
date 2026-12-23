package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// App is what the server knows of an app.
type App struct {
	store.App
	app.Status // at this moment
}

// NewApp is what a caller chooses when creating an app.
type NewApp struct {
	Name     string
	Machine  string // empty for the only one that there is
	Document app.Document
}

var (
	// ErrAppNotFound means that a project has no app with a name.
	ErrAppNotFound = errors.New("the project has no app with this name")
	// ErrAppNameTaken means that another app of the project has the same name.
	ErrAppNameTaken = errors.New("another app of the project already has this name")
	// ErrMachineRequired means that the server cannot choose the machine of an app.
	ErrMachineRequired = errors.New("the app needs a machine")
	// ErrRevisionChanged means that an app is not as whoever asked for something knew
	// it. An OtherRevisionError says how it is.
	ErrRevisionChanged = errors.New("the app has another revision now, and nothing changed")
	// ErrDrift means that an app is not as Nori recorded it. A DriftError says how.
	ErrDrift = app.ErrDrift
	// ErrAppOutdated means that Nori does not change an app that should run while it has an
	// older value of a secret. An AppOutdatedError says which app it is.
	ErrAppOutdated = errors.New("the app still has an older secret value")
	// ErrMachineOffline means that nothing can be done on a machine for now, and that
	// nothing was.
	ErrMachineOffline = errors.New("the machine is offline, and nothing changed")
	// ErrBusy means that another operation has to end first. A BusyError says which
	// one.
	ErrBusy = errors.New("another operation did not end yet")
	// ErrJob means that an app is a job, which does not go on.
	ErrJob = errors.New("the app is a job, which runs once and ends, and nothing changed. To run it: nori app run")
	// ErrNotJob means that an app is not a job, and goes on instead.
	ErrNotJob = errors.New("the app is not a job, and nothing changed. To start it: nori app start")
	// ErrRunsOnlyJob means that a change should run an app that is not a job.
	ErrRunsOnlyJob = errors.New("the app is not a job. A change starts it again by itself, unless it is stopped")

	errOtherKind = errors.New("whether an app is a job cannot change. Create another app instead")
)

// BusyError is ErrBusy with the ID of the operation that did not end.
type BusyError struct {
	What      string // the app, or the volume data
	Operation string
}

func (e BusyError) Error() string {
	return e.What + " has another operation that did not end yet, and nothing changed"
}

// Unwrap returns ErrBusy.
func (BusyError) Unwrap() error { return ErrBusy }

// DriftError is ErrDrift with what is different in an app.
type DriftError struct {
	app.DriftError
	App string // its full name
}

func (e DriftError) Error() string {
	return fmt.Sprintf("%s. To make the app as Nori recorded it again, which loses those changes: nori app apply %s", e.DriftError, e.App)
}

// AppOutdatedError is ErrAppOutdated with the full name of the app.
type AppOutdatedError struct{ App string }

func (e AppOutdatedError) Error() string {
	return fmt.Sprintf("the app %s still has an older secret value. "+
		"Check that the services it uses accept the current values, then run nori app apply %[1]s before changing it", e.App)
}

// Unwrap returns ErrAppOutdated.
func (AppOutdatedError) Unwrap() error { return ErrAppOutdated }

// Seen is the revision of an app that whoever asks for something knows.
type Seen struct {
	App      string // its ID
	Revision int64  // 0 if the app had none, because it was being created
}

// OtherRevisionError is ErrRevisionChanged with the revision that the app has now.
type OtherRevisionError struct{ Seen, Current Seen }

func (e OtherRevisionError) Error() string {
	if e.Current.App != e.Seen.App {
		return "another app has this name now, and nothing changed"
	}
	return fmt.Sprintf("the app is at the revision %d now, and not at %d anymore, so nothing changed", e.Current.Revision, e.Seen.Revision)
}

func (OtherRevisionError) Unwrap() error { return ErrRevisionChanged }

// Apps describes every app that the access token covers.
func (m *Manager) Apps(ctx context.Context, by access.Identity) ([]App, error) {
	return m.withStates(ctx, func() ([]store.App, error) { return m.control.View(by).Apps(ctx) })
}

// AppsOfProject describes every app of the project with a name. It returns
// access.ErrProjectNotFound if there is none that the access token covers.
func (m *Manager) AppsOfProject(ctx context.Context, by access.Identity, project string) ([]App, error) {
	found, err := m.control.Project(ctx, by, access.ActionReadProject, project, project)
	if err != nil {
		return nil, err
	}
	return m.withStates(ctx, func() ([]store.App, error) { return m.control.View(by).AppsOfProject(ctx, found.ID) })
}

// App describes an app of the project with a name. It returns
// access.ErrProjectNotFound if there is no such project that the access token
// covers, and ErrAppNotFound if the project has no such app.
func (m *Manager) App(ctx context.Context, by access.Identity, project, name string) (App, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return App{}, err
	}
	described, err := m.withStates(ctx, func() ([]store.App, error) {
		again, err := m.control.View(by).App(ctx, found.Project.ID, name)
		if err != nil {
			return nil, err
		}
		return []store.App{again}, nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return App{}, ErrAppNotFound // someone removed it meanwhile
	}
	if err != nil {
		return App{}, err
	}
	return described[0], nil
}

// find returns what the server keeps of an app, for an action that reads something of
// it. It fails as App does.
func (m *Manager) find(ctx context.Context, by access.Identity, action, project, name string) (store.App, error) {
	found, err := m.control.Project(ctx, by, action, project, app.FullName(project, name))
	if err != nil {
		return store.App{}, err
	}
	stored, err := m.control.View(by).App(ctx, found.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		return store.App{}, ErrAppNotFound
	}
	if err != nil {
		return store.App{}, err
	}
	return stored, nil
}

// Place says where an app is.
type Place struct{ Project, App, Machine string } // names

// Places returns where each app that the access token covers is, by the ID of the
// app. It asks nothing of the machines.
func (m *Manager) Places(ctx context.Context, by access.Identity) (map[string]Place, error) {
	stored, err := m.control.View(by).Apps(ctx)
	if err != nil {
		return nil, err
	}
	places := make(map[string]Place, len(stored))
	for i := range stored {
		a := &stored[i]
		places[a.ID] = Place{Project: a.Project.Name, App: a.Name, Machine: a.Machine.Name}
	}
	return places, nil
}

// attempts is how often the server asks the machines about apps that change meanwhile.
const attempts = 3

// withStates reads apps, and asks each machine that has one of them what happens to
// them. It asks all of them at the same time, and one that does not answer hides nothing
// of the others.
//
// An operation can change an app between both, and what the machine says then looks like
// drift. So if an app has drift, and Nori did something to it meanwhile, it asks again.
// An app that still changes after that has no drift that anybody could know of.
func (m *Manager) withStates(ctx context.Context, read func() ([]store.App, error)) ([]App, error) {
	stored, err := read()
	if err != nil {
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		described := m.askForStates(ctx, stored)
		if !slices.ContainsFunc(described, func(a App) bool { return len(a.Drift) > 0 }) {
			return described, nil
		}
		if stored, err = read(); err != nil {
			return nil, err
		}
		now := make(map[string]store.App, len(stored))
		for i := range stored {
			now[stored[i].ID] = stored[i]
		}
		changed := false
		for i := range described {
			a := &described[i]
			if len(a.Drift) > 0 && !isUntouched(a.App, now[a.ID]) {
				a.Drift, changed = nil, true
			}
		}
		if !changed || attempt == attempts {
			return described, nil
		}
	}
}

// isUntouched reports whether Nori did nothing to an app between two moments. The removal
// of its project is no operation of the app.
func isUntouched(before, after store.App) bool {
	return before.ID == after.ID && before.LastOperation == after.LastOperation && isAsRecorded(before) && isAsRecorded(after)
}

// isAsRecorded reports whether an app has to be on its machine as the server recorded it.
// While Nori changes it or removes its project, and after it removed only a part of the
// project, what is different says nothing about what someone else did.
func isAsRecorded(a store.App) bool { return a.Changing == "" && !a.Removing }

func (m *Manager) askForStates(ctx context.Context, stored []store.App) []App {
	machines := map[trust.Fingerprint]*machineStates{}
	for i := range stored {
		a := &stored[i]
		machine := machines[a.Machine.Fingerprint]
		if machine == nil {
			machine = &machineStates{machine: a.Machine, recorded: app.Recorded{}}
			machines[a.Machine.Fingerprint] = machine
		}
		if a.Revision != nil && isAsRecorded(*a) {
			machine.recorded[a.ID] = m.unitOf(*a)
		}
	}
	var asking sync.WaitGroup
	for _, machine := range machines {
		asking.Go(func() { machine.ask(ctx, m.agents) })
	}
	asking.Wait()
	described := make([]App, 0, len(stored))
	for i := range stored {
		described = append(described, App{stored[i], machines[stored[i].Machine.Fingerprint].of(stored[i])})
	}
	return described
}

// unitOf returns how Nori left the unit of an app on its machine. If the server cannot read
// that, nobody knows it anymore, and the app has drift until someone applies it again.
func (m *Manager) unitOf(a store.App) app.Unit {
	unit, err := m.control.UnitOf(a)
	if err != nil {
		slog.Error("could not read how the unit of an app was left", "app", a.ID, "error", err)
		return app.Unit{}
	}
	return unit
}

// machineStates are what a machine says of its apps, if it answers.
type machineStates struct {
	machine  store.Machine
	recorded app.Recorded
	statuses app.Statuses
	answered bool
}

func (s *machineStates) ask(ctx context.Context, agents Agents) {
	agent, err := agents.Of(s.machine.Fingerprint)
	if err != nil {
		return // it is offline
	}
	statuses, err := agent.States(ctx, s.recorded)
	if err != nil {
		if ctx.Err() == nil { // otherwise, whoever asked hung up
			slog.Error("could not ask a machine for the states of its apps", "machine", s.machine.Name, "error", err)
		}
		return
	}
	s.statuses, s.answered = statuses, true
}

func (s *machineStates) of(a store.App) app.Status {
	if !s.answered {
		return app.Status{State: app.StateUnknown}
	}
	status, isKnown := s.statuses[a.ID]
	if _, asked := s.recorded[a.ID]; !asked && len(status.Drift) > 0 {
		status, isKnown = app.Status{}, false // someone else controls the machine
	}
	failed := app.Status{State: app.StateFailed}
	if isKnown && status.State == app.StateFailed && len(status.Drift) == 0 {
		// The machine only says it with a reason. Whether someone wanted it is as below.
		failed.Reason = status.Reason
		status, isKnown = app.Status{}, false
	}
	switch {
	case a.Document.Job:
		recorded := stateOfJob(a)
		switch {
		case status.State == app.StateFinished && recorded == app.StateRunning:
			status.State = app.StateUnknown // it ended, and the server records how once Podman says it
		case !isKnown, status.State == app.StateFinished, status.State == app.StateStopped, status.State == app.StateFailed:
			// The machine says that a job is stopped only if it has drift. The server knows how
			// the job ended, so nothing there says why.
			status.State, status.Reason = recorded, ""
		}
		return status
	case a.Revision == nil:
		return app.Status{State: app.StateStarting, Reason: status.Reason} // the operation that creates it did not end
	case isKnown:
		return status
	case a.Changing == app.Stop, a.Changing == app.Remove, a.Removing:
		return app.Status{State: app.StateStopped} // the server did not record it yet
	case a.Changing == app.Start, a.Changing == app.Restart, (a.Changing.Changes() || a.Changing.AlwaysGivesAgain()) && a.ShouldRun:
		return app.Status{State: app.StateStarting}
	case a.ShouldRun:
		return failed
	default:
		return app.Status{State: app.StateStopped}
	}
}

// stateOfJob is the state of a job that its machine does not run. The server knows how
// the last time ended, and nothing runs the job again by itself.
func stateOfJob(a store.App) app.State {
	run := a.LastRun
	if run == nil {
		return app.StateStopped
	}
	switch run.Result {
	case app.Running:
		if run.Began {
			return app.StateRunning // the server did not record the end yet
		}
		return app.StateStarting
	case app.Succeeded:
		return app.StateFinished
	case app.Abandoned:
		return app.StateUnknown
	default:
		return app.StateFailed
	}
}

// CreateApp starts the operation that creates an app, and returns it. It needs admin
// permission over the project. It returns access.ErrProjectNotFound if there is no
// such project that the access token covers, ErrAppNameTaken if the project has
// another app with the name, access.ErrMachineNotFound if no machine has the one
// that was chosen, ErrMachineRequired if none was chosen and the server has not
// exactly one, ErrMachineOffline if the machine is not connected, a PortInUseError if
// something there has a port that the app needs, ErrVolumeElsewhere if a volume of the
// document is on another machine, a BusyError if another operation is creating or
// deleting one, and an app.InvalidError if the document uses a secret that the project
// does not have, or that is too large for it. The operation creates the volumes that the
// project does not have. The audit log has what was accepted or denied.
func (m *Manager) CreateApp(ctx context.Context, by access.Identity, project string, wanted NewApp) (Operation, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Operation{}, err
	}
	// Whether the caller can create the app is checked below, together with the change.
	// Only then do they learn what this found.
	machine, ports, unusable := m.machineFor(ctx, machines, wanted)
	started, err := m.control.ChangeProject(ctx, by, permissions[app.Create], access.ActionCreateApp, project, app.FullName(project, wanted.Name),
		func(change *store.ProjectChange) (Operation, error) {
			if unusable != nil {
				return Operation{}, unusable
			}
			started, err := change.CreateApp(ctx, wanted.Name, machine.Fingerprint, wanted.Document, ports.free)
			if refusal := portRefusal(err); refusal != nil {
				return Operation{}, access.RefusedError{Reason: refusal}
			}
			switch {
			case errors.Is(err, store.ErrNameTaken):
				return Operation{}, access.RefusedError{Reason: ErrAppNameTaken}
			case errors.Is(err, store.ErrNotFound):
				return Operation{}, access.ErrMachineNotFound
			case err != nil:
				return Operation{}, volumeRefusal(err)
			}
			if err := useSecrets(ctx, change, started); err != nil {
				return Operation{}, err
			}
			if wanted.Document.Job {
				if started, err = change.RunJob(ctx, started); err != nil {
					return Operation{}, err
				}
			}
			// An app of Nori has its port here too, so this comes after the store named it.
			if refusal := ports.check(by, wanted.Document, started.App.ChosenPorts); refusal != nil {
				return Operation{}, access.RefusedError{Reason: refusal}
			}
			if started.Awaited, err = awaitedBy(ctx, change, started); err != nil {
				return Operation{}, err
			}
			return started, nil
		})
	if err != nil {
		return Operation{}, err
	}
	m.begin(started)
	return started, nil
}

// begin makes the machine of an operation that was accepted carry it out. If the
// server is stopping, it ends the operation when it starts again.
func (m *Manager) begin(started Operation) {
	_ = m.work.Go(func(ctx context.Context) { m.carryOut(ctx, started) }) //nolint:errcheck // see above
}

// StartApp starts the operation that makes an app run from now on, and returns it.
// It needs operate permission over the project. It returns
// access.ErrProjectNotFound if there is no such project that the access token
// covers, ErrAppNotFound if the project has no such app, ErrJob if the app is a job, a
// BusyError if the app has an operation that did not end, and ErrMachineOffline if the
// machine is not connected. It records in the audit log what it accepted or denied.
func (m *Manager) StartApp(ctx context.Context, by access.Identity, project, name string) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Start, access.ActionStartApp, project, name, unlessJob(plainly(app.Start)))
}

// StopApp starts the operation that makes an app stay stopped until someone starts
// it, as StartApp does. For a job that an operation runs, it stops only the job, and
// returns that operation, which then ends as if the job had not ended well. An operation
// that does nothing else ends as app.Cancelled.
func (m *Manager) StopApp(ctx context.Context, by access.Identity, project, name string) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Stop, access.ActionStopApp, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if found.Document.Job {
				return stopJob(ctx, change, found)
			}
			return plainly(app.Stop)(ctx, change, found)
		})
}

// stopJob records that someone stopped a job, and returns the operation that runs it. If
// none does, it returns one that ended, because there is nothing to stop.
func stopJob(ctx context.Context, change *store.ProjectChange, job store.App) (Operation, error) {
	holder, err := change.UnfinishedOperation(ctx, job.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Operation{}, err
	}
	if holder.Action == app.Run {
		return cancel(ctx, change, holder.ID)
	}
	if holder.Run != 0 && replaces(holder) {
		return change.ChangeOperation(ctx, holder.ID, func(change *store.OperationChange) error { return change.StopJob(ctx) })
	}
	started, err := change.StartOperation(ctx, job.ID, app.Stop, nil)
	if err != nil || job.LastRun != nil && job.LastRun.Result == app.Abandoned { // it may run without the server knowing it
		return started, err
	}
	return change.EndAtOnce(ctx, started)
}

// RestartApp starts the operation that stops an app, if it runs, and starts it
// again, as StartApp does.
func (m *Manager) RestartApp(ctx context.Context, by access.Identity, project, name string) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Restart, access.ActionRestartApp, project, name, unlessJob(plainly(app.Restart)))
}

// unlessJob returns ErrJob for a job, which only RunApp starts, and otherwise does what
// start does.
func unlessJob(start starting) starting {
	return func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
		if found.Document.Job {
			return Operation{}, access.RefusedError{Reason: ErrJob}
		}
		return start(ctx, change, found)
	}
}

// RunApp starts the operation that runs a job once, as StartApp does. It returns
// ErrNotJob if the app is not a job.
func (m *Manager) RunApp(ctx context.Context, by access.Identity, project, name string) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Run, access.ActionRunApp, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if !found.Document.Job {
				return Operation{}, access.RefusedError{Reason: ErrNotJob}
			}
			return startRun(ctx, change, found)
		})
}

// startRun starts an operation that runs a job as it is. If someone replaced a secret while
// the job ran, the job gets the new value first.
func startRun(ctx context.Context, change *store.ProjectChange, job store.App) (Operation, error) {
	started, err := change.StartOperation(ctx, job.ID, app.Run, nil)
	if err != nil {
		return Operation{}, err
	}
	needs, err := change.NeedsSecrets(ctx, job.ID)
	if err != nil {
		return Operation{}, err
	}
	if needs {
		if err := change.UseSecretsAgain(ctx, started); err != nil {
			return Operation{}, secretRefusal(err)
		}
	}
	return change.RunJob(ctx, started)
}

// ApplyApp starts the operation that makes an app as Nori recorded it again, as StartApp
// does. It loses what is not as Nori recorded it, and is the only way out of drift
// besides removing the app. One that should be stopped stays stopped.
func (m *Manager) ApplyApp(ctx context.Context, by access.Identity, project, name string) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Apply, access.ActionApplyApp, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			started, err := change.StartOperation(ctx, found.ID, app.Apply, nil)
			if err != nil {
				return Operation{}, err
			}
			if err := change.UseSecretsAgain(ctx, started); err != nil {
				return Operation{}, secretRefusal(err)
			}
			return started, nil
		})
}

// RemoveApp starts the operation that removes an app, as StartApp does. It needs
// admin permission over the project, and the revision that a person confirmed. If the
// app has another one now, or another app has the name, it returns an
// OtherRevisionError.
func (m *Manager) RemoveApp(ctx context.Context, by access.Identity, project, name string, confirmed Seen) (StartedChange, error) {
	return m.changeApp(ctx, by, app.Remove, access.ActionRemoveApp, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != confirmed {
				return Operation{}, OtherRevisionError{confirmed, current}
			}
			if err := checkNotNeeded(ctx, change, name); err != nil {
				return Operation{}, err
			}
			return change.StartOperation(ctx, found.ID, app.Remove, nil)
		})
}

// ChangeApp starts the operation that gives an app another document, as StartApp does.
// It needs admin permission over the project, and the revision from which whoever asks
// made the document. If the app is not at that one, it returns an OtherRevisionError.
// If something of the machine has a port that the document adds, it returns a
// PortInUseError, and an app.InvalidError if the document uses a secret that the project
// does not have, or if the values of its secrets are too large. If the app has that
// document already, the operation ended when it returns, and did nothing. The answer then
// says what is not as Nori recorded it, which stays like that.
//
// A job runs with its new document only if runs says so, and then also if it has that
// document already. For an app that is not a job, runs is refused with ErrRunsOnlyJob.
func (m *Manager) ChangeApp(ctx context.Context, by access.Identity, project, name string, from Seen, document app.Document, runs bool) (StartedChange, error) {
	// As in CreateApp, the caller learns what this found only if they can change the app.
	ports, unusable := m.portsForChange(ctx, by, project, name, func(store.App) (app.Document, error) { return document, nil })
	return m.changeApp(ctx, by, app.Change, access.ActionChangeApp, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != from {
				return Operation{}, OtherRevisionError{from, current}
			}
			if document.Job != found.Document.Job {
				return Operation{}, app.InvalidError{Option: "job", Reason: errOtherKind}
			}
			if runs && !document.Job {
				return Operation{}, ErrRunsOnlyJob
			}
			if runs {
				has, err := change.Document(ctx, found)
				if err != nil {
					return Operation{}, err
				}
				if document.Is(has) {
					return startRun(ctx, change, found)
				}
			}
			started, err := change.StartOperation(ctx, found.ID, app.Change, &document)
			if err != nil {
				return Operation{}, err
			}
			if !runs {
				has, err := change.Document(ctx, found)
				if err != nil {
					return Operation{}, err
				}
				if document.Is(has) {
					return change.EndAtOnce(ctx, started)
				}
			}
			if unusable != nil {
				return Operation{}, unusable
			}
			if err := useSecrets(ctx, change, started); err != nil {
				return Operation{}, err
			}
			if started, err = change.PlaceVolumes(ctx, started); err != nil {
				return Operation{}, err
			}
			started, refusal, err := ports.reserve(ctx, change, by, started)
			if refusal != nil {
				return Operation{}, access.RefusedError{Reason: refusal}
			}
			if err != nil || !runs {
				return started, err
			}
			return change.RunJob(ctx, started)
		})
}

// portsForChange returns what the machine of an app says of the ports that a document
// adds to it, or why it says nothing. The function returns the document for the app. It
// finds nothing for an app or a document that does not exist, or that whoever asks does
// not see.
func (m *Manager) portsForChange(ctx context.Context, by access.Identity, project, name string, documentFor func(store.App) (app.Document, error)) (machinePorts, error) {
	view := m.control.View(by)
	of, err := view.Project(ctx, project)
	if errors.Is(err, store.ErrProjectNotFound) {
		return machinePorts{}, nil
	}
	if err != nil {
		return machinePorts{}, err
	}
	found, err := view.App(ctx, of.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		return machinePorts{}, nil
	}
	if err != nil {
		return machinePorts{}, err
	}
	document, err := documentFor(found)
	if errors.Is(err, store.ErrNotFound) {
		return machinePorts{}, nil
	}
	if err != nil {
		return machinePorts{}, err
	}
	ports, err := m.askForPorts(ctx, found.Machine, found, document)
	if err != nil {
		return machinePorts{}, access.RefusedError{Reason: err}
	}
	return ports, nil
}

// seenOf is what someone knows who sees an app now.
func seenOf(a store.App) Seen {
	seen := Seen{App: a.ID}
	if a.Revision != nil {
		seen.Revision = a.Revision.Number
	}
	return seen
}

// starting starts an operation on an app that was found, or says why not. The document of the
// app is in outline.
type starting func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error)

// plainly starts an operation that needs nothing but its action.
func plainly(action app.Action) starting {
	return func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
		return change.StartOperation(ctx, found.ID, action, nil)
	}
}

// StartedChange is an operation on an app that existed.
type StartedChange struct {
	Operation
	// Drift is what is not as Nori recorded it, if the operation did nothing and ended.
	// Any other one is refused then, or leaves nothing of it.
	Drift []app.Drift
}

// errTouched means that Nori did something to an app after its machine was asked about
// it, so that nobody knows whether the app has drift.
var errTouched = errors.New("the app has another operation since its machine was asked about it, and nothing changed")

// changeApp starts an operation with an action on an app that exists. The audit log has
// it under the name audited. What start returns can also be an operation that ended, or
// one that its machine began before, and that someone now asked something of.
func (m *Manager) changeApp(ctx context.Context, by access.Identity, action app.Action, audited, project, name string, start starting) (StartedChange, error) {
	for range attempts {
		// Asking takes a while, so it comes before the transaction. Whoever asks for the
		// change can read the app, or is refused below.
		asked, err := m.withStates(ctx, func() ([]store.App, error) { return m.control.View(by).AppsNamed(ctx, project, name) })
		if err != nil {
			return StartedChange{}, err
		}
		var seen App // the zero one if there is none
		if len(asked) > 0 {
			seen = asked[0]
		}
		started, err := m.startAsSeen(ctx, by, action, audited, project, name, &seen, start)
		if !errors.Is(err, errTouched) {
			return started, err
		}
	}
	return m.startAsSeen(ctx, by, action, audited, project, name, nil, start)
}

// startAsSeen does what changeApp does, for an app as its machine just said that it is. It
// returns errTouched if Nori did something to the app since. Without what the machine
// said, only the machine finds out whether the app has drift, before it begins.
func (m *Manager) startAsSeen(ctx context.Context, by access.Identity, action app.Action, audited, project, name string, seen *App, start starting) (StartedChange, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return StartedChange{}, err
	}
	started, err := m.control.ChangeProject(ctx, by, permissions[action], audited, project, app.FullName(project, name), func(change *store.ProjectChange) (StartedChange, error) {
		found, err := change.App(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return StartedChange{}, ErrAppNotFound
		}
		if err != nil {
			return StartedChange{}, err
		}
		started, err := start(ctx, change, found)
		if busy, ok := errors.AsType[store.BusyError](err); ok {
			return StartedChange{}, access.RefusedError{Reason: BusyError{What: "the app", Operation: busy.Operation}}
		}
		if errors.Is(err, ErrRevisionChanged) {
			return StartedChange{}, access.RefusedError{Reason: err}
		}
		if err != nil {
			return StartedChange{}, volumeRefusal(err)
		}
		isNew := started.ID != found.LastOperation // otherwise, it runs a job that someone stopped now
		var drift []app.Drift
		if seen != nil && isNew {
			if !isUntouched(seen.App, found) {
				return StartedChange{}, errTouched // which undoes the operation, as each error below does
			}
			drift = seen.Drift
		}
		// Nori has nothing to do to stop a job that it does not run, but someone else can
		// have started the job.
		didNothing := !started.EndedAt.IsZero()
		if started.Action.NeedsNoDrift() && len(drift) > 0 && (!didNothing || action == app.Stop) {
			return StartedChange{}, access.RefusedError{Reason: DriftError{app.DriftError{Drift: drift}, app.FullName(project, name)}}
		}
		if didNothing {
			return StartedChange{started, drift}, nil
		}
		if isNew {
			if started.Awaited, err = awaitedBy(ctx, change, started); err != nil {
				return StartedChange{}, err
			}
		}
		if !slices.ContainsFunc(machines, func(m access.Machine) bool { return m.Online && m.Fingerprint == found.Machine.Fingerprint }) {
			return StartedChange{}, access.RefusedError{Reason: ErrMachineOffline}
		}
		// A change that does not work gives the app its unit from before again, with the older
		// value, which someone may have replaced because it leaked. A stopped app does not start
		// with that value, and a job never goes back.
		if action.Changes() && !found.Document.Job && found.ShouldRun && len(found.Outdated) > 0 {
			return StartedChange{}, access.RefusedError{Reason: AppOutdatedError{app.FullName(project, name)}}
		}
		return StartedChange{Operation: started}, nil
	})
	if err != nil {
		return StartedChange{}, err
	}
	switch {
	case !started.EndedAt.IsZero():
	case started.Allowed:
		m.tell(started.Operation)
	default:
		m.begin(started.Operation)
	}
	return started, nil
}

// machineFor returns the machine of a new app, with what it says of its ports, or why
// the app cannot be there.
func (m *Manager) machineFor(ctx context.Context, machines []access.Machine, wanted NewApp) (access.Machine, machinePorts, error) {
	machine, err := choose(machines, wanted.Machine)
	if err != nil {
		return access.Machine{}, machinePorts{}, err
	}
	if !machine.Online {
		return access.Machine{}, machinePorts{}, access.RefusedError{Reason: ErrMachineOffline}
	}
	ports, err := m.askForPorts(ctx, machine.Machine, store.App{}, wanted.Document)
	if err != nil {
		return access.Machine{}, machinePorts{}, access.RefusedError{Reason: err}
	}
	return machine, ports, nil
}

// choose returns the machine with a name, or the only one if the name is empty.
func choose(machines []access.Machine, name string) (access.Machine, error) {
	if name != "" {
		i := slices.IndexFunc(machines, func(m access.Machine) bool { return m.Name == name })
		if i < 0 {
			return access.Machine{}, access.ErrMachineNotFound
		}
		return machines[i], nil
	}
	switch len(machines) {
	case 0:
		return access.Machine{}, fmt.Errorf("%w, and there is none yet", ErrMachineRequired)
	case 1:
		return machines[0], nil
	default:
		names := make([]string, 0, len(machines))
		for i := range machines {
			names = append(names, machines[i].Name)
		}
		return access.Machine{}, fmt.Errorf("%w. Choose one of these: %s", ErrMachineRequired, strings.Join(names, ", "))
	}
}
