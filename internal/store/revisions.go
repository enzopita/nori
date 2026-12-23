package store

import (
	"context"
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
	document int64            // ID of the document
	Volumes  []RevisionVolume // by folder
	Secrets  []RevisionSecret // by name
}

// RevisionVolume is a volume that an app has or had in a revision.
type RevisionVolume struct {
	PlacedVolume
	Deleted bool // whether it was deleted since, so that no app can have it again
}

// RevisionSecret is a secret that an app uses or used in a revision.
type RevisionSecret struct {
	ID, Name string
	Deleted  bool // whether it was deleted since. Another one can have its name now
}

// revisions returns the ones that a condition allows, by number, without their
// documents. The first entry of an operation in the audit log is of whoever started it, and
// the audit log has only the whole one, such as the import that created an app. The condition
// on its ID lets the database use the index.
func revisions(ctx context.Context, db querier, condition string, args ...any) ([]MadeRevision, error) {
	rows, err := db.QueryContext(ctx, `SELECT revisions.number, revisions.image, revisions.tried_at IS NOT NULL, revisions.ready,
			revisions.operation_id, revisions.created_at, operations.action, coalesce(operations.back_to, 0),
			audit_log.user_name, audit_log.access_token_name
		FROM revisions
		JOIN apps ON apps.id = revisions.app_id
		JOIN projects ON projects.id = apps.project_id
		JOIN operations ON operations.id = revisions.operation_id
		JOIN audit_log ON audit_log.id = (SELECT min(id) FROM audit_log WHERE operation_id = coalesce(operations.part_of, operations.id) AND operation_id <> '')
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
	made, err := first(revisions(ctx, db, `revisions.app_id = ?2 AND revisions.number = ?3 AND `+condition, value, appID, number))
	if err != nil {
		return WholeRevision{}, err
	}
	whole := WholeRevision{MadeRevision: made}
	if err := db.QueryRowContext(ctx, `SELECT document_id FROM revisions WHERE app_id = ? AND number = ?`, appID, number).Scan(&whole.document); err != nil {
		return WholeRevision{}, err
	}
	documents, err := wholeDocuments(ctx, db, whole.document)
	if err != nil {
		return WholeRevision{}, fmt.Errorf("the revision %d of the app %s: %w", number, appID, err)
	}
	whole.Document = documents[whole.document]
	if whole.Volumes, err = volumesOfRevision(ctx, db, whole.Operation); err != nil {
		return WholeRevision{}, err
	}
	if whole.Secrets, err = secretsOfRevision(ctx, db, whole.Operation); err != nil {
		return WholeRevision{}, err
	}
	return whole, nil
}

// volumesOfRevision returns the volumes of the revision that an operation made, by
// folder.
func volumesOfRevision(ctx context.Context, db querier, operation string) ([]RevisionVolume, error) {
	rows, err := db.QueryContext(ctx, `SELECT volumes.id, volumes.name, operation_volumes.folder, operation_volumes.created, operation_volumes.from_image,
			volumes.removed_at IS NOT NULL
		FROM operation_volumes JOIN volumes ON volumes.id = operation_volumes.volume_id
		WHERE operation_volumes.operation_id = ? ORDER BY operation_volumes.folder`, operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []RevisionVolume
	for rows.Next() {
		var v RevisionVolume
		if err := rows.Scan(&v.ID, &v.Name, &v.Folder, &v.Created, &v.FromImage, &v.Deleted); err != nil {
			return nil, err
		}
		found = append(found, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// secretsOfRevision returns the secrets of the revision that an operation made, by name.
func secretsOfRevision(ctx context.Context, db querier, operation string) ([]RevisionSecret, error) {
	rows, err := db.QueryContext(ctx, `SELECT secrets.id, secrets.name, secrets.removed_at IS NOT NULL
		FROM operation_secrets JOIN secrets ON secrets.id = operation_secrets.secret_id
		WHERE operation_secrets.operation_id = ? ORDER BY secrets.name`, operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []RevisionSecret
	for rows.Next() {
		var s RevisionSecret
		if err := rows.Scan(&s.ID, &s.Name, &s.Deleted); err != nil {
			return nil, err
		}
		found = append(found, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// Revisions returns every revision of the app with an ID, by number, if its project is
// covered.
func (v View) Revisions(ctx context.Context, appID string) ([]MadeRevision, error) {
	return revisions(ctx, v.db, `revisions.app_id = ?2 AND `+coveredByToken, v.by, appID)
}

// Revision returns the revision with a number of the app with an ID. It returns
// ErrNotFound if there is none, or if its project is not covered.
func (v View) Revision(ctx context.Context, appID string, number int64) (WholeRevision, error) {
	return atOneMoment(ctx, v.db, func(db querier) (WholeRevision, error) {
		return wholeRevision(ctx, db, coveredByToken, v.by, appID, number)
	})
}

// Revision returns the revision with a number of the app with an ID, or ErrNotFound if
// there is none in the project.
func (c *ProjectChange) Revision(ctx context.Context, appID string, number int64) (WholeRevision, error) {
	return wholeRevision(ctx, c.tx, `projects.id = ?1`, c.Project.ID, appID, number)
}
