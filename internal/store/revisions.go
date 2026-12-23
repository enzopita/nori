package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/app"
)

// WholeRevision is all that the store keeps of a revision.
type WholeRevision struct {
	Revision
	Document app.Document
}

// Revision returns the revision with a number of the app with an ID, or ErrNotFound if
// there is none.
func (c *ProjectChange) Revision(ctx context.Context, appID string, number int64) (WholeRevision, error) {
	found := WholeRevision{Number: number}
	var document string
	err := c.tx.QueryRowContext(ctx, `SELECT revisions.document, revisions.image, revisions.operation_id
		FROM revisions JOIN apps ON apps.id = revisions.app_id
		WHERE revisions.app_id = ? AND revisions.number = ? AND apps.project_id = ?`, appID, number, c.Project.ID).
		Scan(&document, &found.Image, &found.Operation)
	if errors.Is(err, sql.ErrNoRows) {
		return WholeRevision{}, ErrNotFound
	}
	if err != nil {
		return WholeRevision{}, err
	}
	if err := json.Unmarshal([]byte(document), &found.Document); err != nil {
		return WholeRevision{}, fmt.Errorf("the revision %d of the app %s is damaged: %w", number, appID, err)
	}
	return found, nil
}
