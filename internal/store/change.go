package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/enzopita/nori/internal/app"
)

// change is a change that is open: what it does happens together with its entry in
// the audit log, or not at all.
type change struct {
	tx      *sql.Tx
	sealer  sealer
	by      int64  // ID of the access token
	project string // ID of the project that it is about, or empty if it is about none
	entry   *AuditEntry
	relaxed app.RelaxedByAction // which protections it takes away from its apps
}

func (c *change) relax(relaxed app.RelaxedByAction) {
	c.relaxed, c.entry.Relaxed = relaxed, WrittenRelaxed(relaxed)
}

// InstallationChange is an open change to what belongs to no project. What can
// only be done with a permission over the whole installation is a method of it.
type InstallationChange struct{ change }

// ProjectChange is an open change to one project. Whatever changes something that
// a project has is a method of it, so that nobody can call it before asking
// whether the access token covers the project.
type ProjectChange struct {
	change
	Project Project
	partOf  string // ID of the operation that the ones that it starts are parts of, or empty
}

// Relaxed is which protections the change takes away from its apps. Whoever may not do
// that has to undo the change.
func (c *ProjectChange) Relaxed() app.Relaxed { return c.relaxed.Relaxed }

// ChangeInstallation makes a change on behalf of the access token with the id by,
// and adds entry to the audit log. It returns ErrRevoked if by was revoked.
// Otherwise, it returns what do returns, and nothing changes if that is an error.
func (s *Store) ChangeInstallation(ctx context.Context, by int64, entry AuditEntry, do func(*InstallationChange) error) error {
	return s.change(ctx, by, entry, func(open change) error { return do(&InstallationChange{open}) })
}

// ErrProjectNotFound means that no project has a name, or that the access token
// does not cover it. It is told apart from ErrNotFound, which is about what a
// project has.
var ErrProjectNotFound = errors.New("project not found")

// ChangeProject makes a change to the project with a name, as ChangeInstallation
// does to the installation. It returns ErrProjectNotFound if no project has the
// name, or if by does not cover it.
func (s *Store) ChangeProject(ctx context.Context, by int64, name string, entry AuditEntry, do func(*ProjectChange) error) error {
	return s.change(ctx, by, entry, func(open change) error {
		project, err := findProject(ctx, open.tx, by, name)
		if err != nil {
			return err
		}
		open.project = project.ID
		return do(&ProjectChange{change: open, Project: project})
	})
}

func (s *Store) change(ctx context.Context, by int64, entry AuditEntry, do func(change) error) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
		if err := do(change{tx: tx, sealer: s.sealer, by: by, entry: &entry}); err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
}

// Project returns the project with a name, or ErrProjectNotFound.
func (c *InstallationChange) Project(ctx context.Context, name string) (Project, error) {
	return findProject(ctx, c.tx, c.by, name)
}

// View reads what an access token covers. Whatever reads something that a project
// has is a method of it, and leaves out what the access token does not cover.
type View struct {
	db     querier
	sealer sealer
	by     int64
}

// View returns what the access token with the id by covers.
func (s *Store) View(by int64) View { return View{s.db, s.sealer, by} }

// AtOneMoment calls read with a view in which everything is as it was at one moment. Whoever
// puts more than one read together needs it, or the answer can say what was never true. The
// function read must not wait for anything outside the store.
func (v View) AtOneMoment[T any](ctx context.Context, read func(View) (T, error)) (T, error) {
	return atOneMoment(ctx, v.db, func(db querier) (T, error) { return read(View{db, v.sealer, v.by}) })
}

// InProject is AtOneMoment for what reads something of the project with a name, which
// exists at that moment. It returns ErrProjectNotFound if no project has the name, or if it
// is not covered.
func (v View) InProject[T any](ctx context.Context, name string, read func(View, Project) (T, error)) (T, error) {
	return v.AtOneMoment(ctx, func(view View) (T, error) {
		project, err := view.Project(ctx, name)
		if err != nil {
			var nothing T
			return nothing, err
		}
		return read(view, project)
	})
}

// Projects returns every project that is covered and was not removed, by name.
func (v View) Projects(ctx context.Context) ([]Project, error) {
	rows, err := v.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE removed_at IS NULL AND `+coveredByToken+` ORDER BY name`, v.by)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var projects []Project
	for rows.Next() {
		project, err := scanProject(rows.Scan)
		if err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projects, nil
}

// Project returns the project with a name. It returns ErrProjectNotFound if no project
// has it, or if it is not covered.
func (v View) Project(ctx context.Context, name string) (Project, error) {
	return findProject(ctx, v.db, v.by, name)
}

// querier is the database, or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// findProject returns the project with a name if the access token with the id by
// covers it, or ErrProjectNotFound.
func findProject(ctx context.Context, db querier, by int64, name string) (Project, error) {
	project, err := scanProject(db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE name = ?2 AND removed_at IS NULL AND `+coveredByToken, by, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrProjectNotFound
	}
	return project, err
}
