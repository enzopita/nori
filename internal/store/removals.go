package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/enzopita/nori/internal/app"
)

const (
	removeProject = `'` + string(app.RemoveProject) + `'`
	// projectRemover is the ID of the operation that is removing a project, or NULL.
	projectRemover = `(SELECT removal.id FROM operations AS removal WHERE removal.project_id = projects.id
		AND removal.action = ` + removeProject + ` AND removal.part_of IS NULL AND removal.ended_at IS NULL)`
	// projectPartlyRemoved says whether a machine began to remove a project, or whether
	// nobody will ever know if it did.
	projectPartlyRemoved = `EXISTS (SELECT 1 FROM operations AS removal WHERE removal.project_id = projects.id
		AND removal.action = ` + removeProject + ` AND removal.part_of IS NOT NULL AND (removal.steps <> '[]' OR removal.result = '` + string(app.Abandoned) + `'))`
)

// Contents are what a project has, which goes with it when it is removed.
type Contents struct {
	Apps       []App    // by name, with their documents in outline
	Volumes    []Volume // by name
	Secrets    []Secret // by name
	Registries []string // the ones that it has a credential for, in order
	// Machines are the ones that have something of the project, or can have it, by name.
	Machines []Machine
}

// Contents returns what the project with a name has.
func (c *InstallationChange) Contents(ctx context.Context, project Project) (Contents, error) {
	return contentsOf(ctx, c.tx, project)
}

// Contents returns what a project has, which is covered.
func (v View) Contents(ctx context.Context, project Project) (Contents, error) {
	return atOneMoment(ctx, v.db, func(db querier) (Contents, error) { return contentsOf(ctx, db, project) })
}

func contentsOf(ctx context.Context, db querier, project Project) (Contents, error) {
	var found Contents
	var err error
	if found.Apps, err = appsInOutline(ctx, db, `apps.removed_at IS NULL AND projects.id = ?`, project.ID); err != nil {
		return Contents{}, err
	}
	if found.Volumes, err = volumes(ctx, db, `projects.id = ?`, project.ID); err != nil {
		return Contents{}, err
	}
	if found.Secrets, err = secrets(ctx, db, `projects.id = ?`, project.ID); err != nil {
		return Contents{}, err
	}
	if found.Registries, err = registriesOf(ctx, db, project.ID); err != nil {
		return Contents{}, err
	}
	if found.Machines, err = machinesOf(ctx, db, project.ID); err != nil {
		return Contents{}, err
	}
	return found, nil
}

// machinesOf returns the machines that have an app or a volume of a project. A machine
// can also have a volume that the server never heard of, if nobody knows how an operation
// of the project ended there. It has nothing anymore once it removed the project.
func machinesOf(ctx context.Context, db querier, project string) ([]Machine, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, architecture, fingerprint FROM machines
		WHERE id IN (SELECT machine_id FROM apps WHERE project_id = ?1 AND removed_at IS NULL
				UNION SELECT machine_id FROM volumes WHERE project_id = ?1 AND removed_at IS NULL)
			OR removed_at IS NULL
				AND id IN (SELECT apps.machine_id FROM operations JOIN apps ON apps.id = operations.app_id
					WHERE apps.project_id = ?1 AND operations.result = ?2)
				AND id NOT IN (SELECT machine_id FROM operations WHERE project_id = ?1 AND machine_id IS NOT NULL AND result = ?3
					AND action = `+removeProject+`)
		ORDER BY name`, project, app.Abandoned, app.Succeeded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Machine
	for rows.Next() {
		var machine Machine
		if err := rows.Scan(&machine.Name, &machine.Architecture, (*scannedFingerprint)(&machine.Fingerprint)); err != nil {
			return nil, err
		}
		found = append(found, machine)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

func registriesOf(ctx context.Context, db querier, project string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT registry FROM registry_credentials WHERE project_id = ? ORDER BY registry`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var registry string
		if err := rows.Scan(&registry); err != nil {
			return nil, err
		}
		found = append(found, registry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// UnfinishedOperation returns the ID of an operation of the project that did not end, or
// nothing if every one did.
func (c *InstallationChange) UnfinishedOperation(ctx context.Context, project Project) (string, error) {
	unfinished, err := operationsInOutline(ctx, c.tx, `operations.ended_at IS NULL AND operations.part_of IS NULL AND projects.id = ?`, project.ID)
	if err != nil || len(unfinished) == 0 {
		return "", err
	}
	return unfinished[0].ID, nil
}

// RemoveProject starts the operation that removes a project, with a part for each of
// these machines. If there is none, the project is removed when it returns, and the
// operation ended.
func (c *InstallationChange) RemoveProject(ctx context.Context, project Project, machines []Machine, deletesVolumes bool) (Operation, error) {
	const start = `INSERT INTO operations (id, part_of, project_id, machine_id, deletes_volumes, action, steps, result, reason, unrestored, created_at)
		VALUES (?, ?, ?, (SELECT id FROM machines WHERE fingerprint = ?), ?, ` + removeProject + `, '[]', ?, '', FALSE, unixepoch())`
	whole := newID()
	if _, err := c.tx.ExecContext(ctx, start, whole, nil, project.ID, nil, deletesVolumes, app.Running); err != nil {
		return Operation{}, err
	}
	for _, machine := range machines {
		if _, err := c.tx.ExecContext(ctx, start, newID(), whole, project.ID, machine.Fingerprint[:], deletesVolumes, app.Running); err != nil {
			return Operation{}, err
		}
	}
	started, err := c.accept(ctx, whole)
	if err != nil || len(machines) > 0 {
		return started, err
	}
	if err := forgetProject(ctx, c.tx, project.ID); err != nil {
		return Operation{}, err
	}
	return c.EndAtOnce(ctx, started)
}

// RemoveFromMachine removes the apps and the volumes that the project of the operation
// has on its machine.
func (c *OperationChange) RemoveFromMachine(ctx context.Context) error {
	for _, id := range c.Operation.Removes {
		if err := c.removeApp(ctx, id); err != nil {
			return err
		}
	}
	_, err := c.tx.ExecContext(ctx, `UPDATE volumes SET removed_at = unixepoch()
		WHERE removed_at IS NULL AND project_id = ? AND machine_id = (SELECT machine_id FROM operations WHERE id = ?)`,
		c.Operation.App.Project.ID, c.Operation.ID)
	return err
}

// RemoveProject removes the project of the operation, whose name another one can then
// have.
func (c *OperationChange) RemoveProject(ctx context.Context) error {
	return forgetProject(ctx, c.tx, c.Operation.App.Project.ID)
}

// forgetProject keeps only the history of a project that has nothing on any machine. Its
// old revisions still say which secrets they used, without the values.
func forgetProject(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE secrets SET sealed_value = NULL, removed_at = unixepoch() WHERE removed_at IS NULL AND project_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM registry_credentials WHERE project_id = ?`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE projects SET removed_at = unixepoch() WHERE id = ?`, id)
	return err
}

// MachineContents are what projects have on a machine. Every document is in outline.
type MachineContents struct {
	Machine    Machine
	Apps       []App       // by project and by name
	Volumes    []Volume    // by project and by name
	Unfinished []Operation // the ones that the machine did not end, or its part of them
}

// MachineContents returns what projects have on the machine with a name, or ErrNotFound if
// there is none.
func (c *InstallationChange) MachineContents(ctx context.Context, name string) (MachineContents, error) {
	return machineContentsOf(ctx, c.tx, name)
}

// MachineContents returns what projects have on the machine with a name, or ErrNotFound if
// there is none. It is for an access token that covers every project.
func (v View) MachineContents(ctx context.Context, name string) (MachineContents, error) {
	return atOneMoment(ctx, v.db, func(db querier) (MachineContents, error) { return machineContentsOf(ctx, db, name) })
}

func machineContentsOf(ctx context.Context, db querier, name string) (MachineContents, error) {
	machine, err := findMachine(ctx, db, name)
	if err != nil {
		return MachineContents{}, err
	}
	found := MachineContents{Machine: machine}
	if found.Apps, err = appsInOutline(ctx, db, `apps.removed_at IS NULL AND machines.fingerprint = ?`, machine.Fingerprint[:]); err != nil {
		return MachineContents{}, err
	}
	if found.Volumes, err = volumes(ctx, db, `machines.fingerprint = ?`, machine.Fingerprint[:]); err != nil {
		return MachineContents{}, err
	}
	if found.Unfinished, err = operationsInOutline(ctx, db, unfinishedOfMachine, machine.Fingerprint[:]); err != nil {
		return MachineContents{}, err
	}
	return found, nil
}

// ForgetMachine removes a machine with what projects have on it, which the history keeps.
// Before that, it calls abandon with each operation that the machine did not end.
func (c *InstallationChange) ForgetMachine(ctx context.Context, found MachineContents, abandon func(*OperationChange) error) error {
	for i := range found.Unfinished {
		err := changeOperation(ctx, c.tx, c.sealer, found.Unfinished[i].ID, abandon)
		if err != nil && !errors.Is(err, ErrNotFound) { // it ended with another one, as the parts of an import do
			return err
		}
	}
	for i := range found.Apps {
		if err := removeApp(ctx, c.tx, found.Apps[i].ID); err != nil {
			return err
		}
	}
	if _, err := c.tx.ExecContext(ctx, `UPDATE volumes SET removed_at = unixepoch()
		WHERE removed_at IS NULL AND machine_id = (SELECT id FROM machines WHERE fingerprint = ?)`, found.Machine.Fingerprint[:]); err != nil {
		return err
	}
	return c.RemoveMachine(ctx, found.Machine.Fingerprint)
}
