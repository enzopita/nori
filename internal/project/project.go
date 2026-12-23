// Package project decides about projects and what they have: their apps, the
// revisions of each app, and the operations that change them.
package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/store"
)

// Project is what the server knows of a project.
type Project = store.Project

// Manager decides about the projects of one server. It reaches the data only
// through the access control, which checks what each access token covers.
type Manager struct {
	control *access.Control
	agents  Agents
	work    *background.Group
	// followers has something for each log that someone follows.
	followers chan struct{}
}

// New returns the manager of the projects of the server with this access control and
// these agents. The operations that it starts run in work.
func New(control *access.Control, agents Agents, work *background.Group) *Manager {
	return &Manager{control: control, agents: agents, work: work, followers: make(chan struct{}, maxFollowers)}
}

var (
	// ErrNameTaken means that another project has the same name.
	ErrNameTaken = errors.New("another project already has this name")
	// ErrTooMany means that every range of user IDs belongs to a project (ADR 0013).
	ErrTooMany = errors.New("an installation has at most 256 projects, because each one has its own range of user IDs on every machine")
)

// Projects describes every project that the access token covers.
func (m *Manager) Projects(ctx context.Context, by access.Identity) ([]Project, error) {
	return m.control.View(by).Projects(ctx)
}

// Project describes the project with a name. It returns access.ErrProjectNotFound
// if there is none that the access token covers.
func (m *Manager) Project(ctx context.Context, by access.Identity, name string) (Project, error) {
	return m.control.Project(ctx, by, access.ActionReadProject, name, name)
}

// Create creates a project, and gives it a range of user IDs. It needs admin
// permission over the whole installation. It returns ErrNameTaken if another
// project has the name, and ErrTooMany if there is no range for it. It records in
// the audit log what it did or denied.
func (m *Manager) Create(ctx context.Context, by access.Identity, name string) (Project, error) {
	var created Project
	err := m.control.ChangeInstallation(ctx, by, access.ActionCreateProject, name, func(change *store.InstallationChange) (err error) {
		created, err = change.CreateProject(ctx, name)
		switch {
		case errors.Is(err, store.ErrNameTaken):
			return access.RefusedError{Reason: ErrNameTaken}
		case errors.Is(err, store.ErrNoIDRange):
			return access.RefusedError{Reason: ErrTooMany}
		default:
			return err
		}
	})
	if err != nil {
		return Project{}, err
	}
	return created, nil
}
