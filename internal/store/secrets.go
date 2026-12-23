package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Secret is what the store shows of a secret, which is all but its value.
type Secret struct {
	ID        string // which no other secret ever has, not even a later one with the same name
	Name      string
	ChangedAt time.Time
	// Apps are the names of the apps that use it: in their current revision, or in an
	// operation that did not end.
	Apps []string
	// Outdated are the names of the ones that have an older value.
	Outdated []string
	Version  int64 // of the value, which is higher each time that someone replaces it
	// Replacer is the ID of the operation that is replacing the value, or empty.
	Replacer string
}

// appsUsingIt is a list in JSON of the names of the apps that use the secret of the
// row.
const appsUsingIt = `(SELECT json_group_array(name) FROM (SELECT DISTINCT apps.name FROM operation_secrets
	JOIN operations ON operations.id = operation_secrets.operation_id
	JOIN apps ON apps.id = operations.app_id
	LEFT JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision
	WHERE operation_secrets.secret_id = secrets.id AND apps.removed_at IS NULL
		AND (operations.ended_at IS NULL OR revisions.operation_id = operations.id)
	ORDER BY apps.name))`

// secretLabel names a sealed value. It has what the value is, so that nobody who can
// write to the database can pass one secret off as another, or as another version.
func secretLabel(project, id, name string, version int64) string {
	return fmt.Sprintf("version %d of the secret %s %s of the project %s", version, id, name, project)
}

// Secrets returns the ones of the project with an ID, by name, if it is covered.
func (v View) Secrets(ctx context.Context, project string) ([]Secret, error) {
	return secrets(ctx, v.db, `projects.id = ?2 AND `+coveredByToken, v.by, project)
}

// Secret returns the secret with a name of the project with an ID. It returns
// ErrNotFound if there is none, or if the project is not covered.
func (v View) Secret(ctx context.Context, project, name string) (Secret, error) {
	return findSecret(ctx, v.db, `projects.id = ?2 AND secrets.name = ?3 AND `+coveredByToken, v.by, project, name)
}

// Secret returns the secret of the project with a name, or ErrNotFound if there is
// none.
func (c *ProjectChange) Secret(ctx context.Context, name string) (Secret, error) {
	return findSecret(ctx, c.tx, `projects.id = ? AND secrets.name = ?`, c.Project.ID, name)
}

func findSecret(ctx context.Context, db querier, condition string, args ...any) (Secret, error) {
	found, err := secrets(ctx, db, condition, args...)
	if err != nil {
		return Secret{}, err
	}
	if len(found) == 0 {
		return Secret{}, ErrNotFound
	}
	return found[0], nil
}

func secrets(ctx context.Context, db querier, condition string, args ...any) ([]Secret, error) {
	rows, err := db.QueryContext(ctx, `SELECT secrets.id, secrets.name, secrets.changed_at, `+appsUsingIt+`, `+outdatedApps+`, secrets.version, `+replacer+`
		FROM secrets JOIN projects ON projects.id = secrets.project_id
		WHERE secrets.removed_at IS NULL AND `+condition+` ORDER BY secrets.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Secret
	for rows.Next() {
		var secret Secret
		var changedAt int64
		var apps, outdated string
		if err := rows.Scan(&secret.ID, &secret.Name, &changedAt, &apps, &outdated, &secret.Version, &secret.Replacer); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(apps), &secret.Apps), json.Unmarshal([]byte(outdated), &secret.Outdated)); err != nil {
			return nil, err
		}
		secret.ChangedAt = time.Unix(changedAt, 0).UTC()
		found = append(found, secret)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// CreateSecret gives the project a new secret. It returns ErrNameTaken if another one
// of the project has the name.
func (c *ProjectChange) CreateSecret(ctx context.Context, name string, value app.Hidden) (Secret, error) {
	const version = 1
	secret := Secret{ID: newID(), Name: name, ChangedAt: time.Unix(time.Now().Unix(), 0).UTC(), Version: version}
	sealed := c.sealer.seal(secretLabel(c.Project.ID, secret.ID, name, version), []byte(value))
	added, err := changesRow(ctx, c.tx, `INSERT INTO secrets (id, project_id, name, version, sealed_value, changed_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, name) WHERE removed_at IS NULL DO NOTHING`,
		secret.ID, c.Project.ID, name, version, sealed, secret.ChangedAt.Unix())
	if err != nil {
		return Secret{}, err
	}
	if !added {
		return Secret{}, ErrNameTaken
	}
	return secret, nil
}

// DeleteSecret deletes the value of the secret of the project with an ID for good. What
// is left says that an old revision used this one, and no other with the same name.
func (c *ProjectChange) DeleteSecret(ctx context.Context, id string) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE secrets SET sealed_value = NULL, removed_at = unixepoch() WHERE id = ? AND project_id = ?`, id, c.Project.ID)
	return err
}

// UseSecrets records that an operation uses the secrets of the project with these
// names. It returns how many bytes the value of each one has, by its name, without the
// ones that the project does not have. It returns a BusySecretError if one is being
// replaced.
func (c *ProjectChange) UseSecrets(ctx context.Context, operation string, names []string) (map[string]int, error) {
	wanted, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	_, err = c.tx.ExecContext(ctx, `INSERT INTO operation_secrets (operation_id, secret_id, version)
		SELECT ?, id, version FROM secrets WHERE project_id = ? AND removed_at IS NULL AND name IN (SELECT value FROM json_each(?))`,
		operation, c.Project.ID, string(wanted))
	if err != nil {
		return nil, err
	}
	if err := c.refuseReplacing(ctx, operation); err != nil {
		return nil, err
	}
	return c.sizesOfSecrets(ctx, operation)
}

// sizesOfSecrets returns how many bytes the value of each secret has that an operation
// uses, by its name.
func (c *ProjectChange) sizesOfSecrets(ctx context.Context, operation string) (map[string]int, error) {
	rows, err := c.tx.QueryContext(ctx, `SELECT secrets.name, length(secrets.sealed_value)
		FROM operation_secrets JOIN secrets ON secrets.id = operation_secrets.secret_id WHERE operation_secrets.operation_id = ?`, operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sizes := map[string]int{}
	for rows.Next() {
		var name string
		var sealed int
		if err := rows.Scan(&name, &sealed); err != nil {
			return nil, err
		}
		sizes[name] = sealed - c.sealer.aead.Overhead()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sizes, nil
}

// UseSecretsAgain records that an operation uses the secrets of the revision that its app
// has. They are the same ones, and not others that got their names. It returns a
// BusySecretError if one is being replaced, unless the operation is a part of that.
func (c *ProjectChange) UseSecretsAgain(ctx context.Context, operation Operation) error {
	_, err := c.tx.ExecContext(ctx, `INSERT INTO operation_secrets (operation_id, secret_id, version)
		SELECT ?, secrets.id, secrets.version FROM apps
		JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision
		JOIN operation_secrets AS used ON used.operation_id = revisions.operation_id
		JOIN secrets ON secrets.id = used.secret_id
		WHERE apps.id = ?`, operation.ID, operation.App.ID)
	if err != nil {
		return err
	}
	return c.refuseReplacing(ctx, operation.ID)
}

// UnreadableSecretError is ErrUnreadable for the secret with a name.
type UnreadableSecretError struct {
	Name string
	err  error
}

func (e UnreadableSecretError) Error() string { return e.err.Error() }

func (e UnreadableSecretError) Unwrap() error { return e.err }

// Secrets returns the values of the secrets that the operation uses, by name. It returns
// an UnreadableSecretError if the key of the server does not open one. Only an operation
// reads them, to give them to its machine.
func (c *OperationChange) Secrets(ctx context.Context) (map[string]app.Hidden, error) {
	rows, err := c.tx.QueryContext(ctx, `SELECT secrets.id, secrets.name, secrets.version, operation_secrets.version, secrets.sealed_value
		FROM operation_secrets JOIN secrets ON secrets.id = operation_secrets.secret_id WHERE operation_secrets.operation_id = ?
		ORDER BY secrets.name`, c.Operation.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := map[string]app.Hidden{}
	for rows.Next() {
		var id, name string
		var version, accepted int64
		var sealed []byte
		if err := rows.Scan(&id, &name, &version, &accepted, &sealed); err != nil {
			return nil, err
		}
		if sealed == nil {
			return nil, errors.New("a secret of the operation was deleted")
		}
		if version != accepted { // nothing replaces a secret while an operation needs its value
			return nil, errors.New("a secret of the operation was replaced")
		}
		value, err := c.sealer.open(secretLabel(c.Operation.App.Project.ID, id, name, version), sealed)
		if errors.Is(err, ErrUnreadable) {
			return nil, UnreadableSecretError{name, err}
		}
		if err != nil {
			return nil, err
		}
		values[name] = app.Hidden(value)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return values, nil
}
