package project

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// AcceptMachine lets in the agent of a machine that was refused, as
// access.Control.AcceptAgent does. The operations that the agent has no permission for
// end as abandoned, because nobody can find out what happened to them.
func (m *Manager) AcceptMachine(ctx context.Context, by access.Identity, name, refusal string) (access.AcceptedAgent, error) {
	return m.control.AcceptAgent(ctx, by, name, refusal, func(change *store.OperationChange) error {
		return abandon(ctx, change, "the agent of the machine was accepted without a record of the operation")
	})
}

// ErrMachineInUse means that a machine cannot be removed, because of what projects have on
// it.
var ErrMachineInUse = errors.New("the machine is in use, so it was not removed")

// MachineInUseError is an ErrMachineInUse that names what is on the machine.
type MachineInUseError struct{ Contents store.MachineContents }

func (e MachineInUseError) Error() string {
	var things []string
	add := func(one, several string, names []string) {
		switch len(names) {
		case 0:
		case 1:
			things = append(things, one+" "+names[0])
		default:
			things = append(things, several+" "+strings.Join(names, ", "))
		}
	}
	add("the app", "the apps", namesOf(e.Contents.Apps, func(a store.App) string { return app.FullName(a.Project.Name, a.Name) }))
	add("the volume", "the volumes", namesOf(e.Contents.Volumes, func(v store.Volume) string { return app.FullName(v.Project.Name, v.Name) }))
	add("the unfinished operation", "the unfinished operations", MachineContents{MachineContents: e.Contents}.Operations())
	return ErrMachineInUse.Error() + ": it has " + strings.Join(things, "; ")
}

// Is reports whether target is ErrMachineInUse.
func (MachineInUseError) Is(target error) bool { return target == ErrMachineInUse }

func namesOf[T any](things []T, name func(T) string) []string {
	names := make([]string, 0, len(things))
	for i := range things {
		names = append(names, name(things[i]))
	}
	return names
}

// shownID is the ID that people see of an operation that a machine carries out. For a part,
// it is the one of the operation that it belongs to.
func shownID(operation Operation) string { return cmp.Or(operation.PartOf, operation.ID) }

// RemoveMachine removes a machine, which loses its access at once: every agent with its
// certificate is disconnected, and cannot connect again. It needs admin permission over
// the whole installation. It returns access.ErrMachineNotFound if no machine has the name,
// and a MachineInUseError if a project has something on it. The audit log has what was
// done or denied.
func (m *Manager) RemoveMachine(ctx context.Context, by access.Identity, name string) error {
	var removed trust.Fingerprint
	_, err := m.control.ChangeInstallation(ctx, by, access.ActionRemoveMachine, name, func(change *store.InstallationChange) (access.Nothing, error) {
		found, err := change.MachineContents(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return access.Nothing{}, access.ErrMachineNotFound
		}
		if err != nil {
			return access.Nothing{}, err
		}
		if len(found.Apps) > 0 || len(found.Volumes) > 0 || len(found.Unfinished) > 0 {
			return access.Nothing{}, access.RefusedError{Reason: MachineInUseError{found}}
		}
		removed = found.Machine.Fingerprint
		return access.Nothing{}, change.RemoveMachine(ctx, removed)
	})
	if err != nil {
		return err
	}
	m.agents.Disconnect(removed)
	return nil
}

// ErrMachineChanged means that a machine does not have what whoever asked to forget it saw.
var ErrMachineChanged = errors.New("the machine does not have the same things anymore, and nothing was forgotten")

// MachineContents are what projects have on a machine at this moment, which leaves them
// when the machine is forgotten.
type MachineContents struct {
	store.MachineContents
	Online bool // whether the machine is connected
}

// Operations are the IDs of the operations that the machine did not end, as people see
// them. Several of its parts can be of the same one.
func (c MachineContents) Operations() []string {
	ids := make([]string, 0, len(c.Unfinished))
	for i := range c.Unfinished {
		if id := shownID(c.Unfinished[i]); !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// Seen changes whenever the machine gets or loses something, so that whoever confirms that
// it is forgotten can say what they saw.
func (c MachineContents) Seen() string {
	things := []string{"machine " + hex.EncodeToString(c.Machine.Fingerprint[:])}
	for i := range c.Apps {
		things = append(things, "app "+c.Apps[i].ID)
	}
	for i := range c.Volumes {
		things = append(things, "volume "+c.Volumes[i].ID)
	}
	for i := range c.Unfinished {
		things = append(things, "operation "+c.Unfinished[i].ID)
	}
	return digestOf(things)
}

// ContentsOfMachine describes what projects have on the machine with a name. It needs what
// forgetting the machine needs, and fails as that does. The audit log has it as an attempt
// to forget the machine if it was denied.
func (m *Manager) ContentsOfMachine(ctx context.Context, by access.Identity, name string) (MachineContents, error) {
	if err := m.control.AskInstallation(ctx, by, access.ActionForgetMachine, name); err != nil {
		return MachineContents{}, err
	}
	stored, err := m.control.View(by).MachineContents(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return MachineContents{}, access.ErrMachineNotFound
	}
	if err != nil {
		return MachineContents{}, err
	}
	_, err = m.agents.Of(stored.Machine.Fingerprint)
	return MachineContents{MachineContents: stored, Online: err == nil}, nil
}

// ForgetMachine removes a machine as RemoveMachine does, with what projects have on it,
// and returns that. Nothing changes on the machine, which can be offline. Its operations
// end as abandoned, and its apps and volumes leave their projects. It needs admin
// permission over the whole installation. It returns access.ErrMachineNotFound if no
// machine has the name, and ErrMachineChanged if the machine has something else now than
// what was seen, as MachineContents.Seen says it. The audit log has what was done or
// denied.
func (m *Manager) ForgetMachine(ctx context.Context, by access.Identity, name, seen string) (MachineContents, error) {
	forgotten, err := m.control.ChangeInstallation(ctx, by, access.ActionForgetMachine, name, func(change *store.InstallationChange) (MachineContents, error) {
		stored, err := change.MachineContents(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			return MachineContents{}, access.ErrMachineNotFound
		}
		if err != nil {
			return MachineContents{}, err
		}
		found := MachineContents{MachineContents: stored}
		if found.Seen() != seen {
			return MachineContents{}, access.RefusedError{Reason: ErrMachineChanged}
		}
		if err := change.ForgetMachine(ctx, stored, func(open *store.OperationChange) error {
			return abandon(ctx, open, "the machine was forgotten before it said how the operation ended")
		}); err != nil {
			return MachineContents{}, err
		}
		return found, nil
	})
	if err != nil {
		return MachineContents{}, err
	}
	// Whoever follows the log of an app hears that it is gone, and not that its machine is
	// offline.
	m.followers.endOf(namesOf(forgotten.Apps, func(a store.App) string { return a.ID }))
	m.agents.Disconnect(forgotten.Machine.Fingerprint)
	return forgotten, nil
}

// abandon ends an operation that the machine was let begin, and that nobody will ever
// know the end of.
func abandon(ctx context.Context, change *store.OperationChange, reason string) error {
	return end(ctx, change, abandoned(reason))
}

// abandoned is the outcome of an operation that nobody will ever know the end of, as settle
// reads it.
func abandoned(reason string) app.Outcome {
	return app.Outcome{Result: app.Abandoned, Reason: reason, Applied: true}
}
