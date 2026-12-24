package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Operation is what the store keeps of an operation.
type Operation struct {
	ID     string
	Action app.Action
	// App is as it is now. An operation that is about no app has here only its project
	// and its machine, and one that covers several machines only its project.
	App      App
	Document *app.Document  // the one that the operation gives to the app, if it does
	document int64          // ID of the document, or 0
	Volumes  []PlacedVolume // the ones that the operation gives to the app
	Deletes  VolumeName     // the volume that the operation deletes, if it does
	// Removes are the IDs of the apps that the machine still has of the project that the
	// operation removes.
	Removes []string
	// Replaces is the secret that the operation replaces, if it does. It is empty in its
	// parts.
	Replaces SecretName
	// WithoutPart are the apps that use that secret, and for which no machine has to do
	// anything now.
	WithoutPart []AppWithoutPart
	// DeletesVolumes says that a person confirmed that the volumes of the project go too.
	DeletesVolumes bool
	// Images are the ones that the operation downloads for an import, by their complete
	// name. Each one has its exact version once the machine has it, and is empty before.
	Images map[string]string
	// PartOf is the ID of the operation that this is a part of, or empty. Parts are the
	// ones of an operation that covers several machines or creates several apps, one for
	// each thing that ends separately.
	PartOf   string
	Parts    []Operation
	Revision int64 // number of the one that the operation made, or 0 if it made none
	// Run is the number of the time that a job runs because of the operation, or 0 if no
	// job does. A later one has a higher number.
	Run int64
	// RunsAnew says that the job gets its secrets again before it runs, because its machine
	// has an older version of one.
	RunsAnew bool
	BackTo   *OldRevision // the one that the operation goes back to, if it does
	Steps    []BegunStep
	Result   app.Result
	Reason   string // why it did not succeed, or why it does not go on now while it runs
	// Unrestored is the one of app.Outcome.
	Unrestored bool
	// Allowed says that the machine may have changed something.
	Allowed bool
	// Awaited are the apps for which the machine waits before it starts this one. They
	// are here only until the operation is given to the machine, right after it was
	// accepted, because the machine has them from then on.
	Awaited []app.Awaited
	// Image is the exact version that the import of the operation downloaded for its app.
	// Only the other parts of the import say it, so the store never has it here.
	Image string
	// CancelRequested says that someone cancelled it, and that it did not end since. It ends
	// as app.Cancelled only if the machine hears that in time.
	CancelRequested bool
	// StopRequested says the same of the job that the operation runs, which is all that
	// was stopped.
	StopRequested bool
	CreatedAt     time.Time
	EndedAt       time.Time // zero while it runs
}

// AppWithoutPart is an app that an operation names, and for which it has no part. Its names
// are the ones that it has or had last.
type AppWithoutPart struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Machine string `json:"machine"`
	// Runs says that it is a job that ran then, and not an app of a machine that was offline.
	Runs bool `json:"runs"`
}

// GivesAgain is the one of app.Order.
func (o *Operation) GivesAgain() bool { return o.Action.AlwaysGivesAgain() || o.RunsAnew }

// ReplacesSecret reports whether the operation is the one that replaces a secret, and not a
// part of it.
func (o *Operation) ReplacesSecret() bool { return o.Replaces.ID != "" }

// hasMachine reports whether one machine carries the operation out. Otherwise, its parts do.
func (o *Operation) hasMachine() bool { return o.App.Machine.Name != "" }

// OldRevision is a revision that an app had before.
type OldRevision struct {
	Number int64
	Image  string // exact version
	// ImageLacksCheck is the one of Revision.
	ImageLacksCheck bool
}

// BegunStep is a step that an operation began.
type BegunStep struct {
	Step app.Step `json:"step"`
	At   int64    `json:"at"` // seconds since 1970, when the server learned it
}

const (
	operationColumns = appColumns + `, operations.id, operations.action, coalesce(operations.document_id, 0), coalesce(given.outline, 'null'), operations.steps, operations.result,
		operations.reason, operations.unrestored, operations.allowed_at IS NOT NULL,
		operations.cancelled_at IS NOT NULL AND operations.ended_at IS NULL, operations.created_at, operations.ended_at, (` + placedVolumes + `operations.id),
		coalesce((SELECT made.number FROM revisions AS made WHERE made.app_id = apps.id AND made.operation_id = operations.id), 0),
		coalesce((SELECT job_runs.id FROM job_runs WHERE job_runs.operation_id = operations.id), 0),
		operations.action = '` + string(app.Run) + `' AND EXISTS (SELECT 1 FROM operation_secrets WHERE operation_secrets.operation_id = operations.id),
		operations.ended_at IS NULL AND EXISTS (SELECT 1 FROM job_runs WHERE job_runs.operation_id = operations.id AND job_runs.stopped_at IS NOT NULL),
		coalesce(deleted.id, ''), coalesce(deleted.name, ''),
		(SELECT json_group_array(removed.id ORDER BY removed.id) FROM apps AS removed
			WHERE operations.action = ` + removeProject + ` AND removed.project_id = operations.project_id
				AND removed.machine_id = operations.machine_id AND removed.removed_at IS NULL),
		coalesce(operations.deletes_volumes, FALSE), coalesce(operations.part_of, ''), coalesce(operations.images, 'null'),
		coalesce(replaced.id, ''), coalesce(replaced.name, ''),
		(SELECT json_group_array(json_object('id', named.id, 'name', named.name, 'machine', of_named.name, 'runs', json(iif(left_out.runs, 'true', 'false'))) ORDER BY named.name)
			FROM replacements_without_part AS left_out JOIN apps AS named ON named.id = left_out.app_id JOIN machines AS of_named ON of_named.id = named.machine_id
			WHERE left_out.operation_id = operations.id),
		operations.back_to, older.image, older.image_has_check IS FALSE`
	operationTables = `operations
		LEFT JOIN apps ON apps.id = operations.app_id
		LEFT JOIN volumes AS deleted ON deleted.id = operations.volume_id
		LEFT JOIN secrets AS replaced ON replaced.id = operations.secret_id
		JOIN projects ON projects.id = coalesce(apps.project_id, deleted.project_id, operations.project_id)
		LEFT JOIN machines ON machines.id = coalesce(apps.machine_id, deleted.machine_id, operations.machine_id)
		` + lastOfApps + `
		LEFT JOIN documents AS given ON given.id = operations.document_id
		LEFT JOIN revisions AS older ON older.app_id = operations.app_id AND older.number = operations.back_to`
)

// operations returns the ones of a condition, the oldest first, with whole documents. Each
// one has its parts, whose documents are in outline, because an import can have many large ones.
func operations(ctx context.Context, db querier, condition string, args ...any) ([]Operation, error) {
	found, err := operationsInOutline(ctx, db, condition, args...)
	if err != nil {
		return nil, err
	}
	if err := readWhole(ctx, db, found); err != nil {
		return nil, err
	}
	return found, nil
}

// operationsInOutline reads the operations and their parts at one moment, because an operation
// ends together with its last part. The whole documents can come later: they never change.
func operationsInOutline(ctx context.Context, db querier, condition string, args ...any) ([]Operation, error) {
	return atOneMoment(ctx, db, func(db querier) ([]Operation, error) {
		found, err := operationsWithoutParts(ctx, db, condition, args...)
		if err != nil {
			return nil, err
		}
		for i := range found {
			if found[i].hasMachine() {
				continue
			}
			if found[i].Parts, err = operationsWithoutParts(ctx, db, `operations.part_of = ?`, found[i].ID); err != nil {
				return nil, err
			}
		}
		return found, nil
	})
}

func operationsWithoutParts(ctx context.Context, db querier, condition string, args ...any) ([]Operation, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+operationColumns+` FROM `+operationTables+` WHERE `+condition+
		` ORDER BY operations.created_at, machines.name, apps.name, operations.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Operation
	for rows.Next() {
		var o Operation
		var outline, steps, volumes, removes, images, withoutPart string
		var createdAt int64
		var endedAt, backTo sql.NullInt64
		var oldImage sql.NullString
		var oldLacksCheck bool
		o.App, err = scanApp(rows.Scan, &o.ID, &o.Action, &o.document, &outline, &steps, &o.Result, &o.Reason, &o.Unrestored, &o.Allowed, &o.CancelRequested, &createdAt, &endedAt, &volumes, &o.Revision,
			&o.Run, &o.RunsAnew, &o.StopRequested, &o.Deletes.ID, &o.Deletes.Name, &removes, &o.DeletesVolumes, &o.PartOf, &images,
			&o.Replaces.ID, &o.Replaces.Name, &withoutPart, &backTo, &oldImage, &oldLacksCheck)
		if err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(outline), &o.Document), json.Unmarshal([]byte(steps), &o.Steps),
			json.Unmarshal([]byte(volumes), &o.Volumes), json.Unmarshal([]byte(removes), &o.Removes),
			json.Unmarshal([]byte(images), &o.Images), json.Unmarshal([]byte(withoutPart), &o.WithoutPart)); err != nil {
			return nil, fmt.Errorf("the operation %s is damaged: %w", o.ID, err)
		}
		o.CreatedAt = time.Unix(createdAt, 0).UTC()
		if endedAt.Valid {
			o.EndedAt = time.Unix(endedAt.Int64, 0).UTC()
		}
		if backTo.Valid {
			o.BackTo = &OldRevision{backTo.Int64, oldImage.String, oldLacksCheck}
		}
		found = append(found, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

func findOperation(ctx context.Context, db querier, condition string, args ...any) (Operation, error) {
	return first(operations(ctx, db, condition, args...))
}

func findOperationInOutline(ctx context.Context, db querier, condition string, args ...any) (Operation, error) {
	return first(operationsInOutline(ctx, db, condition, args...))
}

// first returns the first one of what was found, or ErrNotFound if there is none.
func first[T any](found []T, err error) (T, error) {
	var none T
	if err != nil {
		return none, err
	}
	if len(found) == 0 {
		return none, ErrNotFound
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

// UnfinishedOperation returns the operation with an ID, or ErrNotFound if there is none or
// if it ended.
func (s *Store) UnfinishedOperation(ctx context.Context, id string) (Operation, error) {
	return findOperation(ctx, s.db, `operations.id = ? AND operations.ended_at IS NULL`, id)
}

// UnfinishedOperationsOf returns every operation that did not end on the machine whose
// certificate has a fingerprint, the oldest first.
func (s *Store) UnfinishedOperationsOf(ctx context.Context, fingerprint [sha256.Size]byte) ([]Operation, error) {
	return operations(ctx, s.db, unfinishedOfMachine, fingerprint[:])
}

// unfinishedOfMachine is the condition for the operations that did not end on the machine
// whose certificate has a fingerprint.
const unfinishedOfMachine = `operations.ended_at IS NULL AND machines.fingerprint = ?`

// accepted is the result in the first entry of an operation in the audit log. The
// other entry has the one of the operation.
const accepted = "accepted"

// BusyError means that an app has an operation that did not end, so that no other
// one can start.
type BusyError struct{ Operation string } // its ID

func (e BusyError) Error() string {
	return "the app has the operation " + e.Operation + ", which did not end"
}

// StartOperation starts an operation on the app of the project with an ID. A
// document is only for an operation that gives one to the app, which then needs
// PlaceVolumes too. What it relaxes is then in Relaxed. In what it returns, the document of
// the app is in outline, as App returns it. It returns a BusyError if the app has an
// operation that did not end.
func (c *ProjectChange) StartOperation(ctx context.Context, appID string, action app.Action, document *app.Document) (Operation, error) {
	id := newID()
	started, err := changesRow(ctx, c.tx, `INSERT INTO operations (id, part_of, app_id, action, steps, result, reason, unrestored, created_at)
		SELECT ?, nullif(?, ''), id, ?, '[]', ?, '', FALSE, unixepoch() FROM apps WHERE id = ? AND project_id = ?
		ON CONFLICT (app_id) WHERE ended_at IS NULL DO NOTHING`, id, c.partOf, action, app.Running, appID, c.Project.ID)
	if err != nil {
		return Operation{}, err
	}
	if !started {
		busy, err := c.UnfinishedOperation(ctx, appID)
		if err != nil {
			return Operation{}, err
		}
		return Operation{}, BusyError{cmp.Or(busy.PartOf, busy.ID)}
	}
	c.entry.Operation, c.entry.Result = id, accepted
	if document != nil {
		kept, err := addDocument(ctx, c.tx, *document)
		if err != nil {
			return Operation{}, err
		}
		return c.give(ctx, id, kept, *document)
	}
	return findOperationInOutline(ctx, c.tx, `operations.id = ?`, id)
}

// give makes an operation that this change started give a document to its app, which the
// store keeps with an ID.
func (c *ProjectChange) give(ctx context.Context, operation string, id int64, document app.Document) (Operation, error) {
	if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET document_id = ? WHERE id = ?`, id, operation); err != nil {
		return Operation{}, err
	}
	given, err := findOperationInOutline(ctx, c.tx, `operations.id = ?`, operation)
	if err != nil {
		return Operation{}, err
	}
	given.Document = &document
	relaxed := document.Relaxed()
	switch {
	case c.partOf == "":
		c.relax(app.RelaxedByAction{Relaxed: relaxed})
	case relaxed.Any(): // an import gives one to each app
		c.relax(c.relaxed.WithApp(given.App.Name, relaxed))
	}
	return given, nil
}

// accept returns the operation that the change started. The entry of the change in the
// audit log then names it, and says that it was accepted. No such operation is about an app,
// and its parts have their documents in outline.
func (c *change) accept(ctx context.Context, operation string) (Operation, error) {
	c.entry.Operation, c.entry.Result = operation, accepted
	return findOperationInOutline(ctx, c.tx, `operations.id = ?`, operation)
}

// again returns an operation that this change read or started as it is now, with the
// documents that it has, because those never change.
func (c *change) again(ctx context.Context, operation Operation) (Operation, error) {
	now, err := findOperationInOutline(ctx, c.tx, `operations.id = ?`, operation.ID)
	if err != nil {
		return Operation{}, err
	}
	now.Document, now.App.Document = operation.Document, operation.App.Document
	return now, nil
}

// StartGoingBack starts an operation that gives an app again what one of its revisions
// had, as StartOperation does.
func (c *ProjectChange) StartGoingBack(ctx context.Context, appID string, to WholeRevision) (Operation, error) {
	started, err := c.StartOperation(ctx, appID, app.GoBack, nil)
	if err != nil {
		return Operation{}, err
	}
	if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET back_to = ? WHERE id = ?`, to.Number, started.ID); err != nil {
		return Operation{}, err
	}
	return c.give(ctx, started.ID, to.document, to.Document)
}

// StartImageUpdate starts an operation that gives an app the document that it has already,
// as StartOperation does.
func (c *ProjectChange) StartImageUpdate(ctx context.Context, of App) (Operation, error) {
	started, err := c.StartOperation(ctx, of.ID, app.UpdateImage, nil)
	if err != nil {
		return Operation{}, err
	}
	document, err := c.Document(ctx, of)
	if err != nil {
		return Operation{}, err
	}
	return c.give(ctx, started.ID, of.document, document)
}

// RunJob records that an operation that this change started runs its app, which is a job.
func (c *ProjectChange) RunJob(ctx context.Context, operation Operation) (Operation, error) {
	if _, err := c.tx.ExecContext(ctx, `INSERT INTO job_runs (app_id, operation_id, revision)
		SELECT apps.id, operations.id, iif(operations.document_id IS NULL, apps.revision, NULL)
		FROM operations JOIN apps ON apps.id = operations.app_id WHERE operations.id = ?`, operation.ID); err != nil {
		return Operation{}, err
	}
	return c.again(ctx, operation)
}

// LastEndedRun returns the number of the last time that the job with an ID ran until its
// operation ended, and the result of that one. It returns ErrNotFound if there is none.
func (c *ProjectChange) LastEndedRun(ctx context.Context, appID string) (number int64, result app.Result, err error) {
	err = c.tx.QueryRowContext(ctx, `SELECT job_runs.id, operations.result FROM job_runs
		JOIN operations ON operations.id = job_runs.operation_id
		WHERE job_runs.app_id = ? AND operations.ended_at IS NOT NULL ORDER BY job_runs.id DESC LIMIT 1`, appID).Scan(&number, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	return number, result, nil
}

// EndAtOnce ends an operation that this change started, because there is nothing to do.
// The audit log has only the entry of the change, with the result.
func (c *change) EndAtOnce(ctx context.Context, operation Operation) (Operation, error) {
	if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET result = ?, ended_at = unixepoch() WHERE id = ?`, app.Succeeded, operation.ID); err != nil {
		return Operation{}, err
	}
	c.entry.Result = string(app.Succeeded)
	c.relax(app.RelaxedByAction{}) // the app is as it was
	return c.again(ctx, operation)
}

// OperationChange is an open change to an operation that did not end. The server
// makes it on its own, because of what someone was allowed to start.
type OperationChange struct {
	tx     *sql.Tx
	sealer sealer
	// Operation has its documents in outline: without the config files, the variables, the
	// entrypoint and the command.
	Operation Operation
	// RemovedApps are the IDs of the apps that the change removed.
	RemovedApps []string
}

// Whole returns the change to the operation that this one is a part of, in the same
// transaction, as this change left it.
func (c *OperationChange) Whole(ctx context.Context) (*OperationChange, error) {
	whole, err := findOperationInOutline(ctx, c.tx, `operations.id = ? AND operations.ended_at IS NULL`, c.Operation.PartOf)
	if err != nil {
		return nil, err
	}
	return &OperationChange{tx: c.tx, sealer: c.sealer, Operation: whole}, nil
}

// ChangePart changes a part of the operation in the same transaction, as ChangeOperation
// does. When do returns, the operation can have ended together with the part.
func (c *OperationChange) ChangePart(ctx context.Context, id string, do func(*OperationChange) error) error {
	return changeOperation(ctx, c.tx, c.sealer, id, do)
}

// ChangeOperation changes the operation with an ID. It returns ErrNotFound only if there
// is none, or if it ended. Otherwise it returns the error of do, and nothing changes if
// there is one.
func (s *Store) ChangeOperation(ctx context.Context, id string, do func(*OperationChange) error) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		return changeOperation(ctx, tx, s.sealer, id, do)
	})
}

func changeOperation(ctx context.Context, tx *sql.Tx, sealer sealer, id string, do func(*OperationChange) error) error {
	operation, err := findOperationInOutline(ctx, tx, `operations.id = ? AND operations.ended_at IS NULL`, id)
	if err != nil {
		return err
	}
	err = do(&OperationChange{tx: tx, sealer: sealer, Operation: operation})
	if errors.Is(err, ErrNotFound) { // which would say that the operation ended
		return fmt.Errorf("could not change the operation %s: %s", id, err.Error())
	}
	return err
}

// ChangeOperation changes an operation on an app of the project because someone asked
// for it, as Store.ChangeOperation does. It returns ErrNotFound also for an operation of
// another project. The entry of the change in the audit log then names the operation, and
// says that it was accepted. It returns the operation as it is after that, with its app as
// StartOperation does.
func (c *ProjectChange) ChangeOperation(ctx context.Context, id string, do func(*OperationChange) error) (Operation, error) {
	if _, err := findOperationInOutline(ctx, c.tx, `operations.id = ? AND projects.id = ?`, id, c.Project.ID); err != nil {
		return Operation{}, err
	}
	return c.changeOperation(ctx, id, do)
}

// ChangeOperation changes an operation of any project, as the one of ProjectChange does.
func (c *InstallationChange) ChangeOperation(ctx context.Context, id string, do func(*OperationChange) error) (Operation, error) {
	return c.changeOperation(ctx, id, do)
}

func (c *change) changeOperation(ctx context.Context, id string, do func(*OperationChange) error) (Operation, error) {
	err := changeOperation(ctx, c.tx, c.sealer, id, func(change *OperationChange) error {
		// The audit log has only the whole operation.
		c.entry.Operation, c.entry.Result = cmp.Or(change.Operation.PartOf, id), accepted
		return do(change)
	})
	if err != nil {
		return Operation{}, err
	}
	after, err := findOperationInOutline(ctx, c.tx, `operations.id = ?`, id)
	if err != nil || after.Document == nil {
		return after, err
	}
	if *after.Document, err = c.document(ctx, after.document); err != nil {
		return Operation{}, err
	}
	return after, nil
}

// Cancel records that someone cancelled the operation, and each part of it that did not
// end, for the machine to hear.
func (c *OperationChange) Cancel(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE operations SET cancelled_at = coalesce(cancelled_at, unixepoch())
		WHERE (id = ?1 OR part_of = ?1) AND ended_at IS NULL`, c.Operation.ID)
	return err
}

// StopJob records that someone stopped the job that the operation runs, for the machine to
// hear.
func (c *OperationChange) StopJob(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE job_runs SET stopped_at = coalesce(stopped_at, unixepoch()) WHERE operation_id = ?`, c.Operation.ID)
	return err
}

// Allow records that the machine can change something from now on.
func (c *OperationChange) Allow(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE operations SET allowed_at = unixepoch() WHERE id = ?`, c.Operation.ID)
	return err
}

// Explain records why the operation does not go on now, or that it does if the reason is
// empty.
func (c *OperationChange) Explain(ctx context.Context, reason string) error {
	if reason == c.Operation.Reason {
		return nil // the server asks each second
	}
	_, err := c.tx.ExecContext(ctx, `UPDATE operations SET reason = ? WHERE id = ?`, reason, c.Operation.ID)
	return err
}

// Begin records which steps the operation began until now. It keeps the ones that it
// has, and when they began, and adds the others after them. An operation begins each step
// once, but an agent from a backup can begin with another one than before.
func (c *OperationChange) Begin(ctx context.Context, steps []app.Step) error {
	all := c.Operation.Steps
	for _, step := range steps {
		if !slices.ContainsFunc(all, func(begun BegunStep) bool { return begun.Step == step }) {
			all = append(all, BegunStep{step, time.Now().Unix()})
		}
	}
	written, err := json.Marshal(all)
	if err != nil {
		return err
	}
	c.Operation.Steps = all
	_, err = c.tx.ExecContext(ctx, `UPDATE operations SET steps = ? WHERE id = ?`, string(written), c.Operation.ID)
	return err
}

// AddRevision gives the app the document of the operation, as its new current
// revision. It says whether the app was tried with it, and whether it became ready.
func (c *OperationChange) AddRevision(ctx context.Context, image string, tried, ready bool) error {
	_, err := c.tx.ExecContext(ctx, `INSERT INTO revisions (app_id, number, operation_id, document_id, image, tried_at, ready, created_at)
		SELECT app_id, 1 + coalesce((SELECT max(number) FROM revisions WHERE app_id = operations.app_id), 0), id, document_id, ?,
			iif(?, unixepoch(), NULL), ?, unixepoch()
		FROM operations WHERE id = ?`, image, tried, ready, c.Operation.ID)
	if err != nil {
		return err
	}
	_, err = c.tx.ExecContext(ctx, `UPDATE apps SET revision = (SELECT max(number) FROM revisions WHERE app_id = apps.id) WHERE id = ?`, c.Operation.App.ID)
	return err
}

// SetImageHasCheck records whether the image of the current revision of the app has a
// health check.
func (c *OperationChange) SetImageHasCheck(ctx context.Context, has bool) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE revisions SET image_has_check = ?2
		WHERE app_id = ?1 AND number = (SELECT revision FROM apps WHERE id = ?1)`, c.Operation.App.ID, has)
	return err
}

// SetShouldRun records whether a person wants the app to run, and so whether its machine
// should start it.
func (c *OperationChange) SetShouldRun(ctx context.Context, shouldRun bool) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE apps SET should_run = ?1, starts = ?1 WHERE id = ?2`, shouldRun, c.Operation.App.ID)
	return err
}

// SetUnit records how the operation left the unit of the app. The unit can have a secret, so
// its digest is sealed.
func (c *OperationChange) SetUnit(ctx context.Context, unit app.Unit) error {
	id := c.Operation.App.ID
	_, err := c.tx.ExecContext(ctx, `UPDATE apps SET sealed_unit = ?, starts = ? WHERE id = ?`, c.sealer.seal(unitLabel(id), []byte(unit.Digest)), unit.Starts, id)
	return err
}

// MarkUnrestored records that the app can still have something of the operation that failed.
func (c *OperationChange) MarkUnrestored(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE operations SET unrestored = TRUE WHERE id = ?`, c.Operation.ID)
	return err
}

// SetImage records the exact version of the image that the app has, and whether that one
// has a health check, if nobody knew it, because the operation that made the revision was
// abandoned.
func (c *OperationChange) SetImage(ctx context.Context, image string, hasCheck bool) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE revisions SET image = ?2, image_has_check = ?3
		WHERE app_id = ?1 AND number = (SELECT revision FROM apps WHERE id = ?1) AND image = ''`, c.Operation.App.ID, image, hasCheck)
	return err
}

// MarkTried records that the app was started with its current revision, and whether it
// became ready with it now. One that was ready before stays so.
func (c *OperationChange) MarkTried(ctx context.Context, ready bool) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE revisions SET tried_at = coalesce(tried_at, unixepoch()), ready = ready OR ?2
		WHERE app_id = ?1 AND number = (SELECT revision FROM apps WHERE id = ?1)`, c.Operation.App.ID, ready)
	return err
}

// ForgetRun records that the operation did not run the job after all.
func (c *OperationChange) ForgetRun(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `DELETE FROM job_runs WHERE operation_id = ?`, c.Operation.ID)
	return err
}

// RemoveApp removes the app, whose name and ports others can then have.
func (c *OperationChange) RemoveApp(ctx context.Context) error {
	return c.removeApp(ctx, c.Operation.App.ID)
}

func (c *OperationChange) removeApp(ctx context.Context, id string) error {
	c.RemovedApps = append(c.RemovedApps, id)
	return removeApp(ctx, c.tx, id)
}

// removeApp keeps only the history of an app, whose name another one can then have.
func removeApp(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM ports WHERE app_id = ?`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE apps SET removed_at = unixepoch() WHERE id = ?`, id)
	return err
}

// End records how the operation ended, and why if it did not succeed. The entry that it adds
// to the audit log is of whoever started the operation. A part adds none, because the
// audit log has the whole operation.
func (c *OperationChange) End(ctx context.Context, result app.Result, reason string) error {
	if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET result = ?, reason = ?, ended_at = unixepoch() WHERE id = ?`,
		result, reason, c.Operation.ID); err != nil {
		return err
	}
	if c.Operation.PartOf != "" {
		return nil
	}
	var entry AuditEntry
	if err := c.tx.QueryRowContext(ctx, `SELECT user_name, access_token_name, access_token_id, access_token_scope, action, target, coalesce(relaxed, '')
		FROM audit_log WHERE operation_id = ? ORDER BY id LIMIT 1`, c.Operation.ID).
		Scan(&entry.User, &entry.AccessTokenName, &entry.AccessTokenID, &entry.AccessTokenScope, &entry.Action, &entry.Target, &entry.Relaxed); err != nil {
		return err
	}
	entry.Operation, entry.Result = c.Operation.ID, string(result)
	return addAuditEntry(ctx, c.tx, entry)
}
