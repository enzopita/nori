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
	// ErrOtherApp means that the app that was confirmed is not the one that has the
	// name now.
	ErrOtherApp = errors.New("another app has this name now, and nothing was removed")
	// ErrBusy means that an app has an operation that did not end. A BusyError says
	// which one.
	ErrBusy = errors.New("the app has another operation that did not end yet, and nothing changed")
	// ErrMachineOffline means that nothing can be done on a machine for now, and that
	// nothing was.
	ErrMachineOffline = errors.New("the machine is offline, and nothing changed")
)

// BusyError is ErrBusy with the ID of the operation that did not end.
type BusyError struct{ Operation string }

func (BusyError) Error() string { return ErrBusy.Error() }

func (BusyError) Unwrap() error { return ErrBusy }

// Apps describes every app that the access token covers.
func (m *Manager) Apps(ctx context.Context, by access.Identity) ([]App, error) {
	stored, err := m.control.View(by).Apps(ctx)
	if err != nil {
		return nil, err
	}
	return m.withStates(ctx, stored), nil
}

// AppsOfProject describes every app of the project with a name. It returns
// access.ErrProjectNotFound if there is none that the access token covers.
func (m *Manager) AppsOfProject(ctx context.Context, by access.Identity, project string) ([]App, error) {
	found, err := m.control.Project(ctx, by, access.ActionReadProject, project, project)
	if err != nil {
		return nil, err
	}
	stored, err := m.control.View(by).AppsOfProject(ctx, found.ID)
	if err != nil {
		return nil, err
	}
	return m.withStates(ctx, stored), nil
}

// App describes an app of the project with a name. It returns
// access.ErrProjectNotFound if there is no such project that the access token
// covers, and ErrAppNotFound if the project has no such app.
func (m *Manager) App(ctx context.Context, by access.Identity, project, name string) (App, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return App{}, err
	}
	return m.withStates(ctx, []store.App{found})[0], nil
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

// withStates asks each machine that has one of the apps what happens to them. It
// asks all of them at the same time, and one that does not answer hides nothing of
// the others.
func (m *Manager) withStates(ctx context.Context, stored []store.App) []App {
	machines := map[trust.Fingerprint]*machineStates{}
	for i := range stored {
		machines[stored[i].Machine.Fingerprint] = &machineStates{machine: stored[i].Machine}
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

// machineStates are what a machine says of its apps, if it answers.
type machineStates struct {
	machine  store.Machine
	statuses app.Statuses
	answered bool
}

func (s *machineStates) ask(ctx context.Context, agents Agents) {
	agent, err := agents.Of(s.machine.Fingerprint)
	if err != nil {
		return // it is offline
	}
	statuses, err := agent.States(ctx)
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
	status, goesOn := s.statuses[a.ID]
	switch {
	case a.Revision == nil:
		return app.Status{State: app.StateStarting} // the operation that creates it did not end
	case goesOn:
		return status
	case a.Changing == app.Stop, a.Changing == app.Remove:
		return app.Status{State: app.StateStopped} // the server did not record it yet
	case a.Changing == app.Start, a.Changing == app.Restart:
		return app.Status{State: app.StateStarting}
	case a.ShouldRun:
		return app.Status{State: app.StateFailed}
	default:
		return app.Status{State: app.StateStopped}
	}
}

// CreateApp starts the operation that creates an app, and returns it. It needs admin
// permission over the project. It returns access.ErrProjectNotFound if there is no
// such project that the access token covers, ErrAppNameTaken if the project has
// another app with the name, access.ErrMachineNotFound if no machine has the one
// that was chosen, ErrMachineRequired if none was chosen and the server has not
// exactly one, ErrMachineOffline if the machine is not connected, and a
// PortInUseError if something there has a port that the app needs. It records in the
// audit log what it accepted or denied.
func (m *Manager) CreateApp(ctx context.Context, by access.Identity, project string, wanted NewApp) (Operation, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Operation{}, err
	}
	// Whether the caller can create the app is checked below, together with the change.
	// Only then do they learn what this found.
	machine, ports, unusable := m.machineFor(ctx, machines, wanted)
	var started Operation
	err = m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionCreateApp, project, app.FullName(project, wanted.Name),
		func(change *store.ProjectChange) error {
			if unusable != nil {
				return unusable
			}
			var err error
			started, err = change.CreateApp(ctx, wanted.Name, machine.Fingerprint, wanted.Document, ports.free)
			if refusal := portRefusal(err); refusal != nil {
				return access.RefusedError{Reason: refusal}
			}
			switch {
			case errors.Is(err, store.ErrNameTaken):
				return access.RefusedError{Reason: ErrAppNameTaken}
			case errors.Is(err, store.ErrNotFound):
				return access.ErrMachineNotFound
			case err != nil:
				return err
			}
			// An app of Nori has its port here too, so this comes after the store named it.
			if refusal := ports.check(by, wanted.Document); refusal != nil {
				return access.RefusedError{Reason: refusal}
			}
			return nil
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
// covers, ErrAppNotFound if the project has no such app, a BusyError if the app has
// an operation that did not end, and ErrMachineOffline if the machine is not
// connected. It records in the audit log what it accepted or denied.
func (m *Manager) StartApp(ctx context.Context, by access.Identity, project, name string) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionOperate, access.ActionStartApp, app.Start, project, name, "")
}

// StopApp starts the operation that makes an app stay stopped until someone starts
// it, as StartApp does.
func (m *Manager) StopApp(ctx context.Context, by access.Identity, project, name string) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionOperate, access.ActionStopApp, app.Stop, project, name, "")
}

// RestartApp starts the operation that stops an app, if it runs, and starts it
// again, as StartApp does.
func (m *Manager) RestartApp(ctx context.Context, by access.Identity, project, name string) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionOperate, access.ActionRestartApp, app.Restart, project, name, "")
}

// RemoveApp starts the operation that removes an app, as StartApp does. It needs
// admin permission over the project. The ID is of the app that a person confirmed. If
// another app has the name since then, it returns ErrOtherApp.
func (m *Manager) RemoveApp(ctx context.Context, by access.Identity, project, name, id string) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionAdmin, access.ActionRemoveApp, app.Remove, project, name, id)
}

// changeApp starts an operation on an app that exists, which needs to have the ID
// confirmed, unless that is empty. The audit log has it under the name audited.
func (m *Manager) changeApp(ctx context.Context, by access.Identity, needs access.Permission, audited string, action app.Action,
	project, name, confirmed string,
) (Operation, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Operation{}, err
	}
	var started Operation
	err = m.control.ChangeProject(ctx, by, needs, audited, project, app.FullName(project, name), func(change *store.ProjectChange) error {
		found, err := change.App(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return ErrAppNotFound
		}
		if err != nil {
			return err
		}
		if confirmed != "" && confirmed != found.ID {
			return access.RefusedError{Reason: ErrOtherApp}
		}
		started, err = change.StartOperation(ctx, found.ID, action, nil)
		if busy, ok := errors.AsType[store.BusyError](err); ok {
			return access.RefusedError{Reason: BusyError{busy.Operation}}
		}
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(machines, func(m access.Machine) bool { return m.Online && m.Fingerprint == found.Machine.Fingerprint }) {
			return access.RefusedError{Reason: ErrMachineOffline} // which undoes the operation
		}
		return nil
	})
	if err != nil {
		return Operation{}, err
	}
	m.begin(started)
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
	ports, err := m.askForPorts(ctx, machine, wanted.Document)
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
