package store

import (
	"context"
	"database/sql"
	"errors"
)

// Project is what the store keeps of a project.
type Project struct {
	ID   int64 // set by the store, and never the one of another project
	Name string
	// IDRange is the number of its range of user IDs, set by the store. No other
	// project has it at the same time.
	IDRange int
}

// ErrNoIDRange means that every range of user IDs belongs to a project.
var ErrNoIDRange = errors.New("no range of user IDs is free")

// freeIDRange is the first range of user IDs that no project ever had. If there is
// none, it is the one that its last project left first, because a machine can still
// have something of that project.
const freeIDRange = `WITH RECURSIVE ranges (number) AS (SELECT 0 UNION ALL SELECT number + 1 FROM ranges WHERE number < 255)
	SELECT number FROM ranges LEFT JOIN projects ON projects.id_range = number
	GROUP BY number HAVING count(projects.id) = count(projects.removed_at) -- each one that had it was removed
	ORDER BY max(projects.removed_at) NULLS FIRST, number LIMIT 1`

// CreateProject creates a project, on behalf of the access token with the id by,
// and adds entry to the audit log. It returns ErrRevoked if by was revoked,
// ErrNoIDRange if there is no range for it, and ErrNameTaken if another project has
// the same name.
func (s *Store) CreateProject(ctx context.Context, by int64, name string, entry AuditEntry) (Project, error) {
	project := Project{Name: name}
	err := s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, freeIDRange).Scan(&project.IDRange)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoIDRange
		}
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO projects (name, id_range) VALUES (?, ?)
			ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`, project.Name, project.IDRange).Scan(&project.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNameTaken
		}
		if err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
	if err != nil {
		return Project{}, err
	}
	return project, nil
}

// Projects returns every project that was not removed, by name.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, id_range FROM projects WHERE removed_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var projects []Project
	for rows.Next() {
		var project Project
		if err := rows.Scan(&project.ID, &project.Name, &project.IDRange); err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projects, nil
}
