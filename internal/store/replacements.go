package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/enzopita/nori/internal/app"
)

// SecretName says which secret it is.
type SecretName struct{ ID, Name string }

const (
	// usesSecretOfRow says whether an app, with its current revision, uses the secret of
	// the row: in that revision, or in an operation that did not end.
	usesSecretOfRow = `EXISTS (SELECT 1 FROM operation_secrets AS used JOIN operations AS holding ON holding.id = used.operation_id
		WHERE used.secret_id = secrets.id AND holding.app_id = apps.id AND (holding.ended_at IS NULL OR holding.id = revisions.operation_id))`
	// replacer is the ID of the operation that is replacing the secret of the row, or empty.
	replacer = `coalesce((SELECT id FROM operations WHERE secret_id = secrets.id AND ended_at IS NULL), '')`
	// outdatedNames is a list in JSON of the names of the secrets of which the last value that
	// the app of the row surely got is an older one.
	outdatedNames = `(SELECT json_group_array(secrets.name ORDER BY secrets.name) FROM app_secrets JOIN secrets ON secrets.id = app_secrets.secret_id
		WHERE app_secrets.app_id = apps.id AND app_secrets.version < secrets.version)`
	// outdatedApps is a list in JSON of the names of the apps of which the last value of the
	// secret of the row that they surely got is an older one.
	outdatedApps = `(SELECT json_group_array(apps.name ORDER BY apps.name) FROM app_secrets JOIN apps ON apps.id = app_secrets.app_id
		WHERE app_secrets.secret_id = secrets.id AND app_secrets.version < secrets.version AND apps.removed_at IS NULL)`
)

// AppsUsing returns the apps that use the secret with a name of the project with a name, by
// name and with their documents in outline. There is none if the project is not covered or
// has no such secret.
func (v View) AppsUsing(ctx context.Context, project, secret string) ([]App, error) {
	return appsInOutline(ctx, v.db, `apps.removed_at IS NULL AND projects.removed_at IS NULL AND projects.name = ?2
		AND EXISTS (SELECT 1 FROM secrets WHERE secrets.project_id = projects.id AND secrets.name = ?3 AND secrets.removed_at IS NULL AND `+usesSecretOfRow+`)
		AND `+coveredByToken, v.by, project, secret)
}

// AppsUsing returns the apps that use the secret with an ID, by name, as App does.
func (c *ProjectChange) AppsUsing(ctx context.Context, secret string) ([]App, error) {
	return appsInOutline(ctx, c.tx, `apps.removed_at IS NULL AND projects.id = ?
		AND EXISTS (SELECT 1 FROM secrets WHERE secrets.id = ? AND `+usesSecretOfRow+`)`, c.Project.ID, secret)
}

// BusySecretError means that a secret is being replaced, so that nothing can start using
// it, nor replace it again.
type BusySecretError struct {
	Secret    string // its name
	Operation string // ID of the one that is replacing it
}

func (e BusySecretError) Error() string {
	return "the secret " + e.Secret + " is being replaced by the operation " + e.Operation
}

// refuseReplacing returns a BusySecretError if an operation that this change started uses
// a secret that another one is replacing.
func (c *ProjectChange) refuseReplacing(ctx context.Context, operation string) error {
	var busy BusySecretError
	err := c.tx.QueryRowContext(ctx, `SELECT secrets.name, replacing.id FROM operation_secrets AS used
		JOIN secrets ON secrets.id = used.secret_id
		JOIN operations AS replacing ON replacing.secret_id = secrets.id AND replacing.ended_at IS NULL
		WHERE used.operation_id = ?1 AND replacing.id IS NOT (SELECT part_of FROM operations WHERE id = ?1)
		ORDER BY secrets.name LIMIT 1`, operation).Scan(&busy.Secret, &busy.Operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return busy
}

// Receivers are the apps that use a secret, by what replacing it does to them.
type Receivers struct {
	Parts []App // the ones whose machines get the new value now
	// Running are the jobs that run with the value that they received, and get the new one
	// the next time that they run.
	Running []App
	// Outdated are the ones that get nothing until someone applies them again.
	Outdated []App
}

// ReplaceSecret gives a secret of the project another value, and starts the operation that
// gives it to apps, with a part for each one that has one. It names the others, for which no
// machine has to do anything now. From then on, only the jobs that run have the value from
// before. If no app has a part, the operation ended when this returns.
//
// It returns a BusySecretError if the secret is being replaced, a BusyError if an app that
// gets a part has an operation that did not end, and ErrNotFound if the secret is not at
// the version of the one that is given.
func (c *ProjectChange) ReplaceSecret(ctx context.Context, secret Secret, value app.Hidden, to Receivers) (Operation, error) {
	whole := newID()
	started, err := changesRow(ctx, c.tx, `INSERT INTO operations (id, project_id, secret_id, action, steps, result, reason, unrestored, created_at)
		VALUES (?, ?, ?, ?, '[]', ?, '', FALSE, unixepoch()) ON CONFLICT (secret_id) WHERE ended_at IS NULL DO NOTHING`,
		whole, c.Project.ID, secret.ID, app.ReplaceSecret, app.Running)
	if err != nil {
		return Operation{}, err
	}
	if !started {
		return Operation{}, BusySecretError{secret.Name, secret.Replacer}
	}
	version := secret.Version + 1
	sealed := c.sealer.seal(secretLabel(c.Project.ID, secret.ID, secret.Name, version), []byte(value))
	replaced, err := changesRow(ctx, c.tx, `UPDATE secrets SET version = ?, sealed_value = ?, changed_at = unixepoch()
		WHERE id = ? AND project_id = ? AND version = ? AND removed_at IS NULL`, version, sealed, secret.ID, c.Project.ID, secret.Version)
	if err != nil {
		return Operation{}, err
	}
	if !replaced {
		return Operation{}, ErrNotFound
	}
	parts := &ProjectChange{change: c.change, Project: c.Project, partOf: whole}
	for i := range to.Parts {
		part, err := parts.StartOperation(ctx, to.Parts[i].ID, app.ReplaceSecret, nil)
		if err != nil {
			return Operation{}, err
		}
		if err := c.UseSecretsAgain(ctx, part); err != nil {
			return Operation{}, err
		}
	}
	for i := range to.Running {
		if err := c.prepareNextRun(ctx, to.Running[i].ID, secret.ID, version); err != nil {
			return Operation{}, err
		}
		if err := c.nameWithoutPart(ctx, whole, to.Running[i].ID, true); err != nil {
			return Operation{}, err
		}
	}
	for i := range to.Outdated {
		if err := c.nameWithoutPart(ctx, whole, to.Outdated[i].ID, false); err != nil {
			return Operation{}, err
		}
	}
	operation, err := c.accept(ctx, whole)
	if err != nil || len(to.Parts) > 0 {
		return operation, err
	}
	return c.EndAtOnce(ctx, operation)
}

func (c *ProjectChange) nameWithoutPart(ctx context.Context, whole, appID string, runs bool) error {
	_, err := c.tx.ExecContext(ctx, `INSERT INTO replacements_without_part (operation_id, app_id, runs) VALUES (?, ?, ?)`, whole, appID, runs)
	return err
}

// prepareNextRun records that a job that runs uses another version of a secret the next time.
// The revision that it has can be another one than the one that its operation makes.
func (c *ProjectChange) prepareNextRun(ctx context.Context, jobID, secretID string, version int64) error {
	if _, err := c.tx.ExecContext(ctx, `UPDATE app_secrets SET version = ? WHERE app_id = ? AND secret_id = ?`, version, jobID, secretID); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, `UPDATE operation_secrets SET next_version = ? WHERE secret_id = ?
		AND operation_id IN (SELECT id FROM operations WHERE app_id = ? AND ended_at IS NULL)`, version, secretID, jobID)
	return err
}

// NeedsSecrets reports whether the machine of a job has an older version of a secret than
// the one that the job uses the next time that it runs.
func (c *ProjectChange) NeedsSecrets(ctx context.Context, jobID string) (needs bool, err error) {
	err = c.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_secrets WHERE app_id = ? AND on_machine < version)`, jobID).Scan(&needs)
	return needs, err
}

// KeepSecrets records that the app has the secrets of the operation from now on, and no
// others. They are as they are now, unless someone replaced one while the operation ran a job.
func (c *OperationChange) KeepSecrets(ctx context.Context) error {
	if _, err := c.tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE app_id = ?`, c.Operation.App.ID); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, `INSERT INTO app_secrets (app_id, secret_id, version, on_machine)
		SELECT ?, secret_id, coalesce(next_version, version), version FROM operation_secrets WHERE operation_id = ?`, c.Operation.App.ID, c.Operation.ID)
	return err
}
