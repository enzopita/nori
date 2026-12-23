package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Operation is what the store keeps of an operation.
type Operation struct {
	ID     string
	Action app.Action
	// App is as it is now. An operation that deletes a volume is about no app, and has
	// here only the project and the machine of the volume.
	App      App
	Document *app.Document  // the one that the operation gives to the app, if it does
	Volumes  []PlacedVolume // the ones that the operation gives to the app
	Deletes  VolumeName     // the volume that the operation deletes, if it does
	Steps    []BegunStep
	Result   app.Result
	Reason   string // why it failed, if it did
	// Allowed says that the machine may have changed something.
	Allowed   bool
	CreatedAt time.Time
	EndedAt   time.Time // zero while it runs
}

// BegunStep is a step that an operation began.
type BegunStep struct {
	Step app.Step `json:"step"`
	At   int64    `json:"at"` // seconds since 1970, when the server learned it
}

const (
	operationColumns = appColumns + `, operations.id, operations.action, operations.document, operations.steps, operations.result,
		operations.reason, operations.allowed_at IS NOT NULL, operations.created_at, operations.ended_at, (` + placedVolumes + `operations.id),
		coalesce(deleted.id, ''), coalesce(deleted.name, '')`
	operationTables = `operations
		LEFT JOIN apps ON apps.id = operations.app_id
		LEFT JOIN volumes AS deleted ON deleted.id = operations.volume_id
		JOIN projects ON projects.id = coalesce(apps.project_id, deleted.project_id)
		JOIN machines ON machines.id = coalesce(apps.machine_id, deleted.machine_id)
		` + currentRevision
)

func operations(ctx context.Context, db querier, condition string, args ...any) ([]Operation, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+operationColumns+` FROM `+operationTables+` WHERE `+condition+
		` ORDER BY operations.created_at, operations.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Operation
	for rows.Next() {
		var o Operation
		var document, steps, volumes string
		var createdAt int64
		var endedAt sql.NullInt64
		o.App, err = scanApp(rows.Scan, &o.ID, &o.Action, &document, &steps, &o.Result, &o.Reason, &o.Allowed, &createdAt, &endedAt, &volumes,
			&o.Deletes.ID, &o.Deletes.Name)
		if err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(document), &o.Document), json.Unmarshal([]byte(steps), &o.Steps),
			json.Unmarshal([]byte(volumes), &o.Volumes)); err != nil {
			return nil, fmt.Errorf("the operation %s is damaged: %w", o.ID, err)
		}
		o.CreatedAt = time.Unix(createdAt, 0).UTC()
		if endedAt.Valid {
			o.EndedAt = time.Unix(endedAt.Int64, 0).UTC()
		}
		found = append(found, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

func findOperation(ctx context.Context, db querier, condition string, args ...any) (Operation, error) {
	found, err := operations(ctx, db, condition, args...)
	if err != nil {
		return Operation{}, err
	}
	if len(found) == 0 {
		return Operation{}, ErrNotFound
	}
	return found[0], nil
}

// Operation returns the operation with an ID, even if its app was removed. It
// returns ErrNotFound if there is none, or if its project is not covered.
func (v View) Operation(ctx context.Context, id string) (Operation, error) {
	return findOperation(ctx, v.db, `operations.id = ?2 AND `+coveredByToken, v.by, id)
}

// UnfinishedOperations returns every operation that did not end, the oldest first.
func (s *Store) UnfinishedOperations(ctx context.Context) ([]Operation, error) {
	return operations(ctx, s.db, `operations.ended_at IS NULL`)
}

// accepted is the result in the first entry of an operation in the audit log. The
// other entry has the one of the operation.
const accepted = "accepted"

// startOperation starts an operation on an app of the project, which uses these
// volumes from now on.
func (c *ProjectChange) startOperation(ctx context.Context, appID string, action app.Action, document app.Document, volumes []PlacedVolume) (Operation, error) {
	written, err := json.Marshal(document)
	if err != nil {
		return Operation{}, err
	}
	id := newID()
	if _, err := c.tx.ExecContext(ctx, `INSERT INTO operations (id, app_id, action, document, steps, result, reason, created_at)
		VALUES (?, ?, ?, ?, '[]', ?, '', unixepoch())`, id, appID, action, string(written), app.Running); err != nil {
		return Operation{}, err
	}
	for _, volume := range volumes {
		if err := useVolume(ctx, c.tx, id, volume); err != nil {
			return Operation{}, err
		}
	}
	return c.accept(ctx, id)
}

// accept returns the operation that the change started. The entry of the change in the
// audit log then names it, and says that it was accepted.
func (c *ProjectChange) accept(ctx context.Context, operation string) (Operation, error) {
	c.entry.Operation, c.entry.Result = operation, accepted
	return findOperation(ctx, c.tx, `operations.id = ?`, operation)
}

// OperationChange is an open change to an operation that did not end. The server
// makes it on its own, because of what someone was allowed to start.
type OperationChange struct {
	tx        *sql.Tx
	sealer    sealer
	Operation Operation
}

// ChangeOperation changes the operation with an ID. It returns ErrNotFound if there
// is none, or if it ended. Otherwise it returns what do returns, and nothing
// changes if that is an error.
func (s *Store) ChangeOperation(ctx context.Context, id string, do func(*OperationChange) error) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		operation, err := findOperation(ctx, tx, `operations.id = ? AND operations.ended_at IS NULL`, id)
		if err != nil {
			return err
		}
		return do(&OperationChange{tx, s.sealer, operation})
	})
}

// Allow records that the machine can change something from now on.
func (c *OperationChange) Allow(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE operations SET allowed_at = unixepoch() WHERE id = ?`, c.Operation.ID)
	return err
}

// Begin records that the operation began these steps, after the ones that it has.
func (c *OperationChange) Begin(ctx context.Context, steps ...app.Step) error {
	all := c.Operation.Steps
	for _, step := range steps {
		all = append(all, BegunStep{step, time.Now().Unix()})
	}
	written, err := json.Marshal(all)
	if err != nil {
		return err
	}
	_, err = c.tx.ExecContext(ctx, `UPDATE operations SET steps = ? WHERE id = ?`, string(written), c.Operation.ID)
	return err
}

// AddRevision gives the app the document of the operation, as its new current
// revision.
func (c *OperationChange) AddRevision(ctx context.Context, image string, ready bool) error {
	_, err := c.tx.ExecContext(ctx, `INSERT INTO revisions (app_id, number, operation_id, document, image, ready, created_at)
		SELECT app_id, 1 + coalesce((SELECT max(number) FROM revisions WHERE app_id = operations.app_id), 0), id, document, ?, ?, unixepoch()
		FROM operations WHERE id = ?`, image, ready, c.Operation.ID)
	if err != nil {
		return err
	}
	_, err = c.tx.ExecContext(ctx, `UPDATE apps SET revision = (SELECT max(number) FROM revisions WHERE app_id = apps.id) WHERE id = ?`, c.Operation.App.ID)
	return err
}

// RemoveApp removes the app, whose name another one can then have.
func (c *OperationChange) RemoveApp(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE apps SET removed_at = unixepoch() WHERE id = ?`, c.Operation.App.ID)
	return err
}

// End records how the operation ended, and why if it failed. The entry that it adds
// to the audit log is of whoever started the operation.
func (c *OperationChange) End(ctx context.Context, result app.Result, reason string) error {
	if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET result = ?, reason = ?, ended_at = unixepoch() WHERE id = ?`,
		result, reason, c.Operation.ID); err != nil {
		return err
	}
	var entry AuditEntry
	if err := c.tx.QueryRowContext(ctx, `SELECT user_name, access_token_name, access_token_id, access_token_scope, action, target
		FROM audit_log WHERE operation_id = ? ORDER BY id LIMIT 1`, c.Operation.ID).
		Scan(&entry.User, &entry.AccessTokenName, &entry.AccessTokenID, &entry.AccessTokenScope, &entry.Action, &entry.Target); err != nil {
		return err
	}
	entry.Operation, entry.Result = c.Operation.ID, string(result)
	return addAuditEntry(ctx, c.tx, entry)
}
