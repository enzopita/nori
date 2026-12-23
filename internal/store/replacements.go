package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
	// outdatedNames is a list in JSON of the names of the secrets of which the app of the
	// row has an older value.
	outdatedNames = `(SELECT json_group_array(secrets.name ORDER BY secrets.name) FROM app_secrets JOIN secrets ON secrets.id = app_secrets.secret_id
		WHERE app_secrets.app_id = apps.id AND app_secrets.version < secrets.version)`
	// outdatedApps is a list in JSON of the names of the apps that have an older value of the
	// secret of the row.
	outdatedApps = `(SELECT json_group_array(apps.name ORDER BY apps.name) FROM app_secrets JOIN apps ON apps.id = app_secrets.app_id
		WHERE app_secrets.secret_id = secrets.id AND app_secrets.version < secrets.version AND apps.removed_at IS NULL)`
)

// AppsUsing returns the apps that use the secret with a name of the project with a name, by
// name. There is none if the project is not covered or has no such secret.
func (v View) AppsUsing(ctx context.Context, project, secret string) ([]App, error) {
	return apps(ctx, v.db, `apps.removed_at IS NULL AND projects.removed_at IS NULL AND projects.name = ?2
		AND EXISTS (SELECT 1 FROM secrets WHERE secrets.project_id = projects.id AND secrets.name = ?3 AND secrets.removed_at IS NULL AND `+usesSecretOfRow+`)
		AND `+coveredByToken, v.by, project, secret)
}

// AppsUsing returns the apps that use the secret with an ID, by name.
func (c *ProjectChange) AppsUsing(ctx context.Context, secret string) ([]App, error) {
	return apps(ctx, c.tx, `apps.removed_at IS NULL AND projects.id = ?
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

// ReplaceSecret gives a secret of the project another value, and starts the operation that
// gives it to apps, with a part for each of these ones. It names the others, which have no
// part, because no machine has to do anything for them now. From then on, nobody has the
// value from before. If no app has a part, the operation ended when this returns.
//
// It returns a BusySecretError if the secret is being replaced, a BusyError if an app that
// gets a part has an operation that did not end, and ErrNotFound if the secret is not at
// the version of the one that is given.
func (c *ProjectChange) ReplaceSecret(ctx context.Context, secret Secret, value app.Hidden, parts, others []App) (Operation, error) {
	whole := newID()
	started, err := changesRow(ctx, c.tx, `INSERT INTO operations (id, project_id, secret_id, action, document, steps, result, reason, created_at)
		VALUES (?, ?, ?, ?, 'null', '[]', ?, '', unixepoch()) ON CONFLICT (secret_id) WHERE ended_at IS NULL DO NOTHING`,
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
	for i := range parts {
		part, err := c.startOperation(ctx, parts[i].ID, app.ReplaceSecret, nil, whole)
		if err != nil {
			return Operation{}, err
		}
		if err := c.UseSecretsAgain(ctx, part); err != nil {
			return Operation{}, err
		}
	}
	for i := range others {
		if _, err := c.tx.ExecContext(ctx, `INSERT INTO replacements_without_part (operation_id, app_id) VALUES (?, ?)`, whole, others[i].ID); err != nil {
			return Operation{}, err
		}
	}
	operation, err := c.accept(ctx, whole)
	if err != nil || len(parts) > 0 {
		return operation, err
	}
	return c.EndAtOnce(ctx, operation)
}

// SizesOfSecrets returns how many bytes the value of each secret has that the current
// revision of an app uses, by its name.
func (c *ProjectChange) SizesOfSecrets(ctx context.Context, a App) (map[string]int, error) {
	if a.Revision == nil {
		return nil, fmt.Errorf("the app %s has no revision yet", a.ID)
	}
	return c.sizesOfSecrets(ctx, a.Revision.Operation)
}

// KeepSecrets records that the app has the secrets of the operation from now on, as they
// are now, and no others.
func (c *OperationChange) KeepSecrets(ctx context.Context) error {
	if _, err := c.tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE app_id = ?`, c.Operation.App.ID); err != nil {
		return err
	}
	_, err := c.tx.ExecContext(ctx, `INSERT INTO app_secrets (app_id, secret_id, version)
		SELECT ?, secret_id, version FROM operation_secrets WHERE operation_id = ?`, c.Operation.App.ID, c.Operation.ID)
	return err
}
