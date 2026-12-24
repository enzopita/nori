package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/enzopita/nori/internal/app"
)

// RegistryCredential is what the store shows of a registry credential, which is all
// but its password.
type RegistryCredential struct {
	Registry string // as app.RegistryOf returns it. A project has one credential for each
	User     string
}

// registryPasswordLabel names a sealed password. It has what the password is for, so
// that nobody who can write to the database can have it sent to another registry, or
// used by another project.
func registryPasswordLabel(project, registry string) string {
	return "password of the project " + project + " for the registry " + registry
}

// RegistryCredentials returns the ones of the project with an ID, by registry, if it
// is covered.
func (v View) RegistryCredentials(ctx context.Context, project string) ([]RegistryCredential, error) {
	rows, err := v.db.QueryContext(ctx, `SELECT registry_credentials.registry, registry_credentials.user_name
		FROM registry_credentials JOIN projects ON projects.id = registry_credentials.project_id
		WHERE projects.id = ?2 AND `+coveredByToken+` ORDER BY registry_credentials.registry`, v.by, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []RegistryCredential
	for rows.Next() {
		var credential RegistryCredential
		if err := rows.Scan(&credential.Registry, &credential.User); err != nil {
			return nil, err
		}
		found = append(found, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// AddRegistryCredential gives the project a credential. It returns ErrNameTaken if
// the project has one for the same registry.
func (c *ProjectChange) AddRegistryCredential(ctx context.Context, credential RegistryCredential, password app.Hidden) error {
	sealed := c.sealer.seal(registryPasswordLabel(c.Project.ID, credential.Registry), []byte(password))
	added, err := changesRow(ctx, c.tx, `INSERT INTO registry_credentials (project_id, registry, user_name, sealed_password) VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id, registry) DO NOTHING`, c.Project.ID, credential.Registry, credential.User, sealed)
	if err != nil {
		return err
	}
	if !added {
		return ErrNameTaken
	}
	return nil
}

// ReplaceRegistryCredential replaces the credential of the project for a registry,
// which keeps its user if the new one has none. It returns the new one, or
// ErrNotFound if the project has none for the registry.
func (c *ProjectChange) ReplaceRegistryCredential(ctx context.Context, credential RegistryCredential, password app.Hidden) (RegistryCredential, error) {
	sealed := c.sealer.seal(registryPasswordLabel(c.Project.ID, credential.Registry), []byte(password))
	err := c.tx.QueryRowContext(ctx, `UPDATE registry_credentials SET user_name = coalesce(nullif(?, ''), user_name), sealed_password = ?
		WHERE project_id = ? AND registry = ? RETURNING user_name`, credential.User, sealed, c.Project.ID, credential.Registry).Scan(&credential.User)
	if errors.Is(err, sql.ErrNoRows) {
		return RegistryCredential{}, ErrNotFound
	}
	if err != nil {
		return RegistryCredential{}, err
	}
	return credential, nil
}

// RemoveRegistryCredential deletes the credential of the project for a registry. It
// returns ErrNotFound if there is none.
func (c *ProjectChange) RemoveRegistryCredential(ctx context.Context, registry string) error {
	removed, err := changesRow(ctx, c.tx, `DELETE FROM registry_credentials WHERE project_id = ? AND registry = ?`, c.Project.ID, registry)
	if err != nil {
		return err
	}
	if !removed {
		return ErrNotFound
	}
	return nil
}

// RegistryCredential returns the credential that the project of the operation has for a
// registry, with its password. It returns ErrNotFound if there is none, and ErrUnreadable
// if the key of the server does not open the password. Only an operation reads a password,
// to give it to its machine.
func (c *OperationChange) RegistryCredential(ctx context.Context, registry string) (app.RegistryCredential, error) {
	project := c.Operation.App.Project.ID
	var user string
	var sealed []byte
	err := c.tx.QueryRowContext(ctx, `SELECT user_name, sealed_password FROM registry_credentials WHERE project_id = ? AND registry = ?`,
		project, registry).Scan(&user, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return app.RegistryCredential{}, ErrNotFound
	}
	if err != nil {
		return app.RegistryCredential{}, err
	}
	password, err := c.sealer.open(registryPasswordLabel(project, registry), sealed)
	if err != nil {
		return app.RegistryCredential{}, err
	}
	return app.RegistryCredential{User: user, Password: app.Hidden(password)}, nil
}
