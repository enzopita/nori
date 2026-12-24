package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

var (
	// ErrProjectChanged means that a project does not have what whoever asked for its
	// removal saw.
	ErrProjectChanged = errors.New("the project does not have the same things anymore, and nothing was removed")
	// ErrVolumesNotConfirmed means that a project has volumes, and that nobody confirmed
	// that they are deleted.
	ErrVolumesNotConfirmed = errors.New("their data would be lost, so deleting them has to be confirmed too, and nothing was removed")
)

// Contents are what a project has at this moment, which goes with it when it is removed.
type Contents struct {
	Project store.Project
	store.Contents
	// Offline are the names of the machines of the project that are not connected.
	Offline []string
}

// Seen changes whenever the project gets or loses something, so that whoever confirms the
// removal can say what they saw.
func (c Contents) Seen() string {
	things := []string{"project " + c.Project.ID}
	for i := range c.Apps {
		things = append(things, "app "+c.Apps[i].ID)
	}
	for i := range c.Volumes {
		things = append(things, "volume "+c.Volumes[i].ID)
	}
	for i := range c.Secrets {
		things = append(things, "secret "+c.Secrets[i].ID)
	}
	for _, registry := range c.Registries {
		things = append(things, "registry "+registry)
	}
	return digestOf(things)
}

// digestOf changes whenever one of these things does. None of them has a line break.
func digestOf(things []string) string {
	digest := sha256.Sum256([]byte(strings.Join(things, "\n")))
	return hex.EncodeToString(digest[:])
}

// ContentsOf describes what the project with a name has. It needs what removing the
// project needs, and fails as that does. The audit log has it as an attempt to remove the
// project if it was denied.
func (m *Manager) ContentsOf(ctx context.Context, by access.Identity, name string) (Contents, error) {
	if _, err := m.control.Project(ctx, by, access.ActionRemoveProject, name, name); err != nil {
		return Contents{}, err
	}
	if err := m.control.AskInstallation(ctx, by, access.ActionRemoveProject, name); err != nil {
		return Contents{}, err
	}
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Contents{}, err
	}
	return m.control.InProject(ctx, by, access.ActionRemoveProject, name, name, func(view store.View, found store.Project) (Contents, error) {
		stored, err := view.Contents(ctx, found)
		if err != nil {
			return Contents{}, err
		}
		return contentsOf(found, stored, machines), nil
	})
}

func contentsOf(project store.Project, stored store.Contents, machines []access.Machine) Contents {
	contents := Contents{Project: project, Contents: stored}
	for _, machine := range stored.Machines {
		if !isOnline(machines, machine.Fingerprint) {
			contents.Offline = append(contents.Offline, machine.Name)
		}
	}
	return contents
}

// Confirmed is what a person said yes to when they removed a project.
type Confirmed struct {
	Seen          string // what Contents.Seen returned
	DeleteVolumes bool
}

// Remove starts the operation that removes a project with all that it has, and returns it.
// Each machine of the project has a part of it. It needs admin permission over the whole
// installation. It returns access.ErrProjectNotFound if there is no such project that the
// access token covers, ErrProjectChanged if the project has something else now than what
// was confirmed, ErrVolumesNotConfirmed if it has volumes and nobody confirmed that they
// are deleted, a BusyError if it has an operation that did not end, and ErrMachineOffline
// if one of its machines is not connected. The audit log has what was accepted or denied.
func (m *Manager) Remove(ctx context.Context, by access.Identity, name string, confirmed Confirmed) (Operation, error) {
	// The whole installation hears below whether the project exists, after whether the
	// request was made before: the project can be gone because of that.
	if !by.Scope.Installation {
		if _, err := m.control.Project(ctx, by, access.ActionRemoveProject, name, name); err != nil {
			return Operation{}, err
		}
	}
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return Operation{}, err
	}
	started, err := m.control.ChangeInstallation(ctx, by, access.ActionRemoveProject, name, func(change *store.InstallationChange) (Operation, error) {
		found, err := change.Project(ctx, name)
		if errors.Is(err, store.ErrProjectNotFound) {
			return Operation{}, access.ErrProjectNotFound
		}
		if err != nil {
			return Operation{}, err
		}
		stored, err := change.Contents(ctx, found)
		if err != nil {
			return Operation{}, err
		}
		unfinished, err := change.UnfinishedOperation(ctx, found)
		if err != nil {
			return Operation{}, err
		}
		if refused := refusal(contentsOf(found, stored, machines), confirmed, unfinished); refused != nil {
			return Operation{}, access.RefusedError{Reason: refused}
		}
		return change.RemoveProject(ctx, found, stored.Machines, confirmed.DeleteVolumes)
	})
	if err != nil {
		return Operation{}, err
	}
	m.beginParts(started)
	return started, nil
}

// refusal says why a project cannot be removed, if it cannot. The operation is one of the
// project that did not end, if there is one.
func refusal(contents Contents, confirmed Confirmed, unfinished string) error {
	switch {
	case unfinished != "":
		return BusyError{What: "the project", Operation: unfinished}
	case contents.Seen() != confirmed.Seen:
		return ErrProjectChanged
	case len(contents.Volumes) > 0 && !confirmed.DeleteVolumes:
		names := make([]string, 0, len(contents.Volumes))
		for i := range contents.Volumes {
			names = append(names, contents.Volumes[i].Name)
		}
		return fmt.Errorf("the project has volumes (%s), and %w", strings.Join(names, ", "), ErrVolumesNotConfirmed)
	case len(contents.Offline) > 0:
		return OfflineError{contents.Offline}
	default:
		return nil
	}
}

// OfflineError is an ErrMachineOffline that says which machines of a project are not
// connected.
type OfflineError struct{ Machines []string }

func (e OfflineError) Error() string {
	return fmt.Sprintf("a project is removed only while all of its machines are online, and %s %s not, so nothing was removed",
		strings.Join(e.Machines, " and "), isOrAre(e.Machines))
}

func isOrAre(names []string) string {
	if len(names) > 1 {
		return "are"
	}
	return "is"
}

// Is reports whether target is ErrMachineOffline.
func (OfflineError) Is(target error) bool { return target == ErrMachineOffline }

// isOnline reports whether the machine with a fingerprint is connected.
func isOnline(machines []access.Machine, fingerprint trust.Fingerprint) bool {
	return slices.ContainsFunc(machines, func(m access.Machine) bool { return m.Online && m.Fingerprint == fingerprint })
}
