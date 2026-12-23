package store

import (
	"context"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Secret is what the store shows of a secret, which is all but its value.
type Secret struct {
	ID        string // which no other secret ever has, not even a later one with the same name
	Name      string
	ChangedAt time.Time
}

// secretLabel names a sealed value. It has what the value is, so that nobody who can
// write to the database can pass one secret off as another, or as another version.
func secretLabel(project, id, name string, version int64) string {
	return fmt.Sprintf("version %d of the secret %s %s of the project %s", version, id, name, project)
}

// Secrets returns the ones of the project with an ID, by name, if it is covered.
func (v View) Secrets(ctx context.Context, project string) ([]Secret, error) {
	rows, err := v.db.QueryContext(ctx, `SELECT secrets.id, secrets.name, secrets.changed_at
		FROM secrets JOIN projects ON projects.id = secrets.project_id
		WHERE secrets.removed_at IS NULL AND projects.id = ?2 AND `+coveredByToken+` ORDER BY secrets.name`, v.by, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Secret
	for rows.Next() {
		var secret Secret
		var changedAt int64
		if err := rows.Scan(&secret.ID, &secret.Name, &changedAt); err != nil {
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
	secret := Secret{ID: newID(), Name: name, ChangedAt: time.Unix(time.Now().Unix(), 0).UTC()}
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
