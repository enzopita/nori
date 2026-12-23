// Package project decides about projects and what they have.
package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// Project is what the server knows of a project.
type Project = store.Project

// Manager decides about the projects of one server.
type Manager struct {
	store   *store.Store
	control *access.Control
}

// New returns the manager of the projects in a store, with the access control of
// their server.
func New(s *store.Store, control *access.Control) *Manager {
	return &Manager{store: s, control: control}
}

var (
	// ErrNameTaken means that another project has the same name.
	ErrNameTaken = errors.New("another project already has this name")
	// ErrTooMany means that every range of user IDs belongs to a project (ADR 0013).
	ErrTooMany = errors.New("an installation has at most 256 projects, because each one has its own range of user IDs on every machine")
)

// Projects describes every project, for anyone with an access token.
func (m *Manager) Projects(ctx context.Context) ([]Project, error) {
	return m.store.Projects(ctx)
}

// Create creates a project, and gives it a range of user IDs. It needs admin
// permission. It returns ErrNameTaken if another project has the name, and ErrTooMany
// if there is no range for it. It records in the audit log what it did or denied.
func (m *Manager) Create(ctx context.Context, by access.Identity, name string) (Project, error) {
	var created Project
	err := m.control.ChangeAsAdmin(ctx, by, access.ActionCreateProject, name, func(by int64, entry store.AuditEntry) (err error) {
		created, err = m.store.CreateProject(ctx, by, name, entry)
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
