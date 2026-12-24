package store

import (
	"context"

	"github.com/enzopita/nori/internal/app"
)

// Dependent is an app of a project that waits for another one before it starts.
type Dependent struct {
	App string // its name
	On  app.Dependency
}

// Dependents returns which apps of the project wait for others, by their names. An app
// that is being changed counts with both documents, the one that it has and the one that
// the operation gives it, because nobody knows yet which one will stay.
func (c *ProjectChange) Dependents(ctx context.Context) ([]Dependent, error) {
	rows, err := c.tx.QueryContext(ctx, `SELECT DISTINCT apps.name, needed.value ->> 'app', needed.value ->> 'until'
		FROM apps
		JOIN (
			SELECT apps.id AS app_id, revisions.document_id FROM apps JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision
			UNION ALL
			SELECT app_id, document_id FROM operations WHERE ended_at IS NULL
		) AS counted ON counted.app_id = apps.id
		JOIN documents ON documents.id = counted.document_id
		JOIN json_each(documents.outline, '$.dependencies') AS needed
		WHERE apps.project_id = ? AND apps.removed_at IS NULL
		ORDER BY 1, 2, 3`, c.Project.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Dependent
	for rows.Next() {
		var d Dependent
		if err := rows.Scan(&d.App, &d.On.App, &d.On.Until); err != nil {
			return nil, err
		}
		found = append(found, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// UnfinishedOperation returns the operation of the app with an ID that did not end, with its
// documents in outline, or ErrNotFound if there is none.
func (c *ProjectChange) UnfinishedOperation(ctx context.Context, appID string) (Operation, error) {
	return findOperationInOutline(ctx, c.tx, `operations.app_id = ? AND operations.ended_at IS NULL`, appID)
}
