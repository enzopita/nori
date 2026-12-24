// Package project decides about projects and what they have: their apps, the
// revisions of each app, and the operations that change them.
package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/store"
)

// Project is what the server knows of a project.
type Project struct {
	store.Project
	State State // at this moment
}

// State says whether a project is there to stay.
type State string

// The states. Nothing but its removal can change a project that is not active.
const (
	Active State = "active"
	// Removing means that its machines are removing what they have of it.
	Removing State = "removing"
	// PartlyRemoved means that some machine removed something of it, or may have, and that
	// the rest waits for a machine to come back, or for someone to remove it again.
	PartlyRemoved State = "partly-removed"
)

// Manager decides about the projects of one server. It reaches the data only
// through the access control, which checks what each access token covers.
type Manager struct {
	control   *access.Control
	agents    Agents
	work      *background.Group
	followers *followers
}

// New returns the manager of the projects of the server with this access control and
// these agents. The operations that it starts run in work.
func New(control *access.Control, agents Agents, work *background.Group) *Manager {
	return &Manager{control: control, agents: agents, work: work, followers: &followers{following: map[*follower]struct{}{}}}
}

var (
	// ErrNameTaken means that another project has the same name.
	ErrNameTaken = errors.New("another project already has this name")
	// ErrTooMany means that every range of user IDs belongs to a project (ADR 0013).
	ErrTooMany = errors.New("an installation has at most 256 projects, because each one has its own range of user IDs on every machine")
)

// Projects describes every project that the access token covers.
func (m *Manager) Projects(ctx context.Context, by access.Identity) ([]Project, error) {
	return m.control.View(by).AtOneMoment(ctx, func(view store.View) ([]Project, error) {
		stored, err := view.Projects(ctx)
		if err != nil {
			return nil, err
		}
		described := make([]Project, 0, len(stored))
		for i := range stored {
			project, err := m.describe(ctx, view, stored[i])
			if err != nil {
				return nil, err
			}
			described = append(described, project)
		}
		return described, nil
	})
}

// describe adds to what a view has of a project the state that it has now. The view has to be
// of one moment, with the project. Otherwise, one that was removed in part would look as if it
// were being removed, if its removal ended in between.
func (m *Manager) describe(ctx context.Context, view store.View, stored store.Project) (Project, error) {
	switch {
	case stored.Remover == "" && stored.PartlyRemoved:
		return Project{stored, PartlyRemoved}, nil
	case stored.Remover == "":
		return Project{stored, Active}, nil
	case !stored.PartlyRemoved:
		return Project{stored, Removing}, nil
	}
	removal, err := view.Operation(ctx, stored.Remover)
	if err != nil {
		return Project{}, err
	}
	if m.now(removal).Result == app.Unknown {
		return Project{stored, PartlyRemoved}, nil
	}
	return Project{stored, Removing}, nil
}

// Project describes the project with a name. It returns access.ErrProjectNotFound
// if there is none that the access token covers.
func (m *Manager) Project(ctx context.Context, by access.Identity, name string) (Project, error) {
	return m.control.InProject(ctx, by, access.ActionReadProject, name, name, func(view store.View, found store.Project) (Project, error) {
		return m.describe(ctx, view, found)
	})
}

// Create creates a project, and gives it a range of user IDs. It needs admin
// permission over the whole installation. It returns ErrNameTaken if another
// project has the name, and ErrTooMany if there is no range for it. It records in
// the audit log what it did or denied.
func (m *Manager) Create(ctx context.Context, by access.Identity, name string) (Project, error) {
	return m.control.ChangeInstallation(ctx, by, access.ActionCreateProject, name, func(change *store.InstallationChange) (Project, error) {
		created, err := change.CreateProject(ctx, name)
		switch {
		case errors.Is(err, store.ErrNameTaken):
			return Project{}, access.RefusedError{Reason: ErrNameTaken}
		case errors.Is(err, store.ErrNoIDRange):
			return Project{}, access.RefusedError{Reason: ErrTooMany}
		case err != nil:
			return Project{}, err
		}
		return Project{created, Active}, nil
	})
}
