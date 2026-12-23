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
	State app.State // at this moment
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
	// ErrMachineOffline means that nothing can be done on a machine for now, and that
	// nothing was.
	ErrMachineOffline = errors.New("the machine is offline, and nothing changed")
)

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
	found, err := m.control.Project(ctx, by, access.ActionReadApp, project, app.FullName(project, name))
	if err != nil {
		return App{}, err
	}
	stored, err := m.control.View(by).App(ctx, found.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		return App{}, ErrAppNotFound
	}
	if err != nil {
		return App{}, err
	}
	return m.withStates(ctx, []store.App{stored})[0], nil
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
		described = append(described, App{App: stored[i], State: machines[stored[i].Machine.Fingerprint].of(stored[i])})
	}
	return described
}

// machineStates are what a machine says of its apps, if it answers.
type machineStates struct {
	machine  store.Machine
	states   app.States
	answered bool
}

func (s *machineStates) ask(ctx context.Context, agents Agents) {
	states, err := agents.States(ctx, s.machine.Fingerprint)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrMachineOffline) { // otherwise, whoever asked hung up
			slog.Error("could not ask a machine for the states of its apps", "machine", s.machine.Name, "error", err)
		}
		return
	}
	s.states, s.answered = states, true
}

func (s *machineStates) of(a store.App) app.State {
	if !s.answered {
		return app.StateUnknown
	}
	state, runs := s.states[a.ID]
	switch {
	case a.Revision == nil:
		return app.StateStarting // the operation that creates it did not end
	case runs:
		return state
	case a.ShouldRun:
		return app.StateFailed
	default:
		return app.StateStopped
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
	// If the server is stopping, it ends the operation when it starts again.
	_ = m.work.Go(func(ctx context.Context) { m.carryOut(ctx, started) }) //nolint:errcheck // see above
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
