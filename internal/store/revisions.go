package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// MadeRevision is a revision with how it came to be.
type MadeRevision struct {
	Revision
	Action app.Action // of the operation that made it
	BackTo int64      // number of the older revision that it repeats, or 0 if it repeats none
	// User is who started that operation, with the access token that has this name.
	User            string
	AccessTokenName string
}

// WholeRevision is all that the store keeps of a revision.
type WholeRevision struct {
	MadeRevision
	Document app.Document
}

// revisions returns the ones that a condition allows, by number, without their
// documents. The first entry of an operation in the audit log is of whoever started it.
// The condition on its ID lets the database use the index.
func revisions(ctx context.Context, db querier, condition string, args ...any) ([]MadeRevision, error) {
	rows, err := db.QueryContext(ctx, `SELECT revisions.number, revisions.image, revisions.tried_at IS NOT NULL, revisions.ready,
			revisions.operation_id, revisions.created_at, operations.action, coalesce(operations.back_to, 0),
			audit_log.user_name, audit_log.access_token_name
		FROM revisions
		JOIN apps ON apps.id = revisions.app_id
		JOIN projects ON projects.id = apps.project_id
		JOIN operations ON operations.id = revisions.operation_id
		JOIN audit_log ON audit_log.id = (SELECT min(id) FROM audit_log WHERE operation_id = operations.id AND operation_id <> '')
		WHERE `+condition+` ORDER BY revisions.number`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []MadeRevision
	for rows.Next() {
		var r MadeRevision
		var createdAt int64
		if err := rows.Scan(&r.Number, &r.Image, &r.Tried, &r.Ready, &r.Operation, &createdAt, &r.Action, &r.BackTo,
			&r.User, &r.AccessTokenName); err != nil {
			return nil, err
		}
		r.CreatedAt = time.Unix(createdAt, 0).UTC()
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// wholeRevision returns the revision with a number of the app with an ID, if a
// condition about the value ?1 allows it. Otherwise, it returns ErrNotFound.
func wholeRevision(ctx context.Context, db querier, condition string, value any, appID string, number int64) (WholeRevision, error) {
	found, err := revisions(ctx, db, `revisions.app_id = ?2 AND revisions.number = ?3 AND `+condition, value, appID, number)
	if err != nil {
		return WholeRevision{}, err
	}
	if len(found) == 0 {
		return WholeRevision{}, ErrNotFound
	}
	whole := WholeRevision{MadeRevision: found[0]}
	var document string
	if err := db.QueryRowContext(ctx, `SELECT document FROM revisions WHERE app_id = ? AND number = ?`, appID, number).Scan(&document); err != nil {
		return WholeRevision{}, err
	}
	if err := json.Unmarshal([]byte(document), &whole.Document); err != nil {
		return WholeRevision{}, fmt.Errorf("the revision %d of the app %s is damaged: %w", number, appID, err)
	}
	return whole, nil
}

// Revisions returns every revision of the app with an ID, by number, if its project is
// covered.
func (v View) Revisions(ctx context.Context, appID string) ([]MadeRevision, error) {
	return revisions(ctx, v.db, `revisions.app_id = ?2 AND `+coveredByToken, v.by, appID)
}

// Revision returns the revision with a number of the app with an ID. It returns
// ErrNotFound if there is none, or if its project is not covered.
func (v View) Revision(ctx context.Context, appID string, number int64) (WholeRevision, error) {
	return wholeRevision(ctx, v.db, coveredByToken, v.by, appID, number)
}

// Revision returns the revision with a number of the app with an ID, or ErrNotFound if
// there is none in the project.
func (c *ProjectChange) Revision(ctx context.Context, appID string, number int64) (WholeRevision, error) {
	return wholeRevision(ctx, c.tx, `projects.id = ?1`, c.Project.ID, appID, number)
}
