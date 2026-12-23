package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Project is what the store keeps of a project.
type Project struct {
	ID   string // set by the store, and never the one of another project
	Name string
	// IDRange is the number of its range of user IDs, set by the store. No other
	// project has it at the same time. It is nil if the access token that asks covers
	// only some projects, because the number tells how many others there were.
	IDRange *int
	// Apps and Machines are the names of its apps, and of the machines where it has
	// some, in order.
	Apps, Machines []string
	// Remover is the ID of the operation that is removing it, or empty.
	Remover string
	// Importer is the ID of the import that creates it, while the images are being
	// downloaded, or empty. Until then, the project can still turn out not to exist.
	Importer string
	// PartlyRemoved says that a machine began to remove it. What is left of it can only
	// be removed too.
	PartlyRemoved bool
}

// projectColumns are what scanProject reads for the access token with the ID ?1.
const projectColumns = `projects.id, projects.name, iif(` + coversInstallation + `, projects.id_range, NULL),
	(SELECT json_group_array(apps.name ORDER BY apps.name) FROM apps
		WHERE apps.project_id = projects.id AND apps.removed_at IS NULL),
	(SELECT json_group_array(DISTINCT machines.name ORDER BY machines.name) FROM apps JOIN machines ON machines.id = apps.machine_id
		WHERE apps.project_id = projects.id AND apps.removed_at IS NULL),
	coalesce(` + projectRemover + `, ''), coalesce(` + projectImporter + `, ''), ` + projectPartlyRemoved

func scanProject(scan func(...any) error) (Project, error) {
	var project Project
	var apps, machines string
	if err := scan(&project.ID, &project.Name, &project.IDRange, &apps, &machines, &project.Remover, &project.Importer, &project.PartlyRemoved); err != nil {
		return Project{}, err
	}
	if err := errors.Join(json.Unmarshal([]byte(apps), &project.Apps), json.Unmarshal([]byte(machines), &project.Machines)); err != nil {
		return Project{}, err
	}
	return project, nil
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

// CreateProject creates a project. It returns ErrNoIDRange if there is no range for
// it, and ErrNameTaken if another project has the same name.
func (c *InstallationChange) CreateProject(ctx context.Context, name string) (Project, error) {
	project := Project{ID: newID(), Name: name}
	err := c.tx.QueryRowContext(ctx, freeIDRange).Scan(&project.IDRange)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrNoIDRange
	}
	if err != nil {
		return Project{}, err
	}
	err = c.tx.QueryRowContext(ctx, `INSERT INTO projects (id, name, id_range) VALUES (?, ?, ?)
		ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`, project.ID, project.Name, project.IDRange).Scan(&project.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrNameTaken
	}
	if err != nil {
		return Project{}, err
	}
	return project, nil
}
