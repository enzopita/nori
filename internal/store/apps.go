package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// App is what the store keeps of an app.
type App struct {
	app.App // with its project
	Machine Machine
	// ShouldRun is what a person wants. Only the machine knows whether the app runs.
	ShouldRun bool
	// Document is the one of the current revision. While the app is being created, it
	// is the one that the app will have.
	Document app.Document
	document int64 // ID of the document
	// ChosenPorts are the ports of the machine that Nori chose for the app, by the one
	// of the container. The app has them until it is removed.
	ChosenPorts map[int]int
	Volumes     []PlacedVolume // the ones that it has with that document
	Revision    *Revision      // the current one, or nil while the app is being created
	// sealedUnit is the digest of the unit as the last operation that got to it left it, or
	// nil if nobody knows. Store.UnitOf reads it.
	sealedUnit []byte
	starts     bool // whether the app starts with the machine, as that operation left it
	// Changing is the action of the operation that did not end, or empty if there is
	// none.
	Changing app.Action
	// Removing says that a machine began to remove the whole project, or is about to.
	Removing bool
	// Outdated are the names of the secrets of which the app may have an older value, until it is
	// applied again. It is empty while an operation gives the app the value that they have.
	Outdated []string
	// LastRun is the last time that the job ran, or may be running, or nil if there is
	// none.
	LastRun *Run
	// LastOperation is the ID of the newest one of the app. If it is still the same and
	// ended, Nori did not touch the app since.
	LastOperation string
}

// Revision is what the store keeps of a revision, besides its document.
type Revision struct {
	Number int64
	Image  string // exact version
	Tried  bool   // whether the app was started with it
	Ready  bool   // whether the app became ready with it
	// ImageLacksCheck says that the machine found no health check in the image. It is
	// false if nobody knows.
	ImageLacksCheck bool
	Operation       string // ID of the operation that made it
	CreatedAt       time.Time
}

// Run is a time that a job ran.
type Run struct {
	Operation string // ID of the one that ran it
	Result    app.Result
	Began     bool      // whether the job got as far as running
	EndedAt   time.Time // zero while the operation runs
}

// RunsJob reports whether the app is a job that runs now, as far as the server knows.
func (a *App) RunsJob() bool {
	return a.LastRun != nil && a.LastRun.Began && a.LastRun.EndedAt.IsZero()
}

// appColumns are what scanApp reads, of appTables, with the document in outline. There is
// no app if they are of an operation that is not about one, and no machine if it covers
// several.
const (
	documentOfApp = `coalesce(revisions.document_id, (SELECT document_id FROM operations WHERE app_id = apps.id ORDER BY created_at DESC LIMIT 1))`
	appColumns    = `coalesce(apps.id, ''), coalesce(apps.name, ''), projects.id, projects.name, projects.id_range,
		coalesce(machines.name, ''), coalesce(machines.fingerprint, zeroblob(32)), coalesce(machines.architecture, ''), coalesce(apps.should_run, FALSE),
		coalesce(` + documentOfApp + `, 0), coalesce((SELECT outline FROM documents WHERE id = ` + documentOfApp + `), 'null'),
		(SELECT json_group_object(container_port, port) FROM ports WHERE app_id = apps.id AND chosen_by_nori),
		(` + placedVolumes + `coalesce(revisions.operation_id, (SELECT id FROM operations WHERE app_id = apps.id ORDER BY created_at DESC LIMIT 1))),
		revisions.number, revisions.image, revisions.tried_at, revisions.ready, revisions.image_has_check IS FALSE, revisions.operation_id, revisions.created_at,
		apps.sealed_unit, coalesce(apps.starts, apps.should_run, FALSE),
		coalesce((SELECT action FROM operations WHERE app_id = apps.id AND ended_at IS NULL), ''),
		coalesce((SELECT id FROM operations WHERE app_id = apps.id ORDER BY rowid DESC LIMIT 1), ''),
		last_run.id, last_run.result, last_run.ended_at,
		EXISTS (SELECT 1 FROM json_each(last_run.steps) WHERE value ->> 'step' = '` + string(app.RunningJob) + `'),
		` + projectRemover + ` IS NOT NULL OR ` + projectPartlyRemoved + `, ` + outdatedNames
	appTables = `apps
		JOIN projects ON projects.id = apps.project_id
		JOIN machines ON machines.id = apps.machine_id
		` + lastOfApps
	// lastOfApps are the current revision of each app, and the last time that it ran, if
	// it is a job.
	lastOfApps = `LEFT JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision
		LEFT JOIN operations AS last_run ON last_run.id =
			(SELECT operation_id FROM job_runs WHERE app_id = apps.id ORDER BY id DESC LIMIT 1)`
)

func scanApp(scan func(...any) error, more ...any) (App, error) {
	var a App
	var outline, ports, volumes, outdated string
	var number, triedAt, createdAt sql.NullInt64
	var image, operation, run, runResult sql.NullString
	var runEndedAt sql.NullInt64
	var ready sql.NullBool
	var lacksCheck, runBegan bool
	if err := scan(append([]any{
		&a.ID, &a.Name, &a.Project.ID, &a.Project.Name, &a.Project.IDRange, &a.Machine.Name, (*scannedFingerprint)(&a.Machine.Fingerprint),
		&a.Machine.Architecture, &a.ShouldRun, &a.document, &outline, &ports, &volumes, &number, &image, &triedAt, &ready, &lacksCheck, &operation, &createdAt,
		&a.sealedUnit, &a.starts, &a.Changing, &a.LastOperation, &run, &runResult, &runEndedAt, &runBegan, &a.Removing, &outdated,
	}, more...)...); err != nil {
		return App{}, err
	}
	if err := errors.Join(json.Unmarshal([]byte(outline), &a.Document), json.Unmarshal([]byte(volumes), &a.Volumes)); err != nil {
		return App{}, fmt.Errorf("the document of the app %s is damaged: %w", a.ID, err)
	}
	if err := json.Unmarshal([]byte(outdated), &a.Outdated); err != nil {
		return App{}, fmt.Errorf("the secrets of the app %s are damaged: %w", a.ID, err)
	}
	if a.Changing.AlwaysGivesAgain() {
		a.Outdated = nil
	}
	if err := json.Unmarshal([]byte(ports), &a.ChosenPorts); err != nil {
		return App{}, fmt.Errorf("the ports of the app %s are damaged: %w", a.ID, err)
	}
	if number.Valid {
		a.Revision = &Revision{
			Number: number.Int64, Image: image.String, Tried: triedAt.Valid, Ready: ready.Bool, ImageLacksCheck: lacksCheck,
			Operation: operation.String, CreatedAt: time.Unix(createdAt.Int64, 0).UTC(),
		}
	}
	if run.Valid {
		a.LastRun = &Run{Operation: run.String, Result: app.Result(runResult.String), Began: runBegan}
		if runEndedAt.Valid {
			a.LastRun.EndedAt = time.Unix(runEndedAt.Int64, 0).UTC()
		}
	}
	return a, nil
}

// UnitOf returns how the last operation that got to it left the unit of an app. It returns
// ErrUnreadable if the key of the server does not open what the store has of it.
func (s *Store) UnitOf(a App) (app.Unit, error) {
	if a.sealedUnit == nil {
		return app.Unit{Starts: a.starts}, nil
	}
	digest, err := s.sealer.open(unitLabel(a.ID), a.sealedUnit)
	if err != nil {
		return app.Unit{}, err
	}
	return app.Unit{Digest: string(digest), Starts: a.starts}, nil
}

// unitLabel names the sealed digest of the unit of an app.
func unitLabel(appID string) string { return "unit of the app " + appID }

// Apps returns every app that is covered and was not removed, by project and by
// name.
func (v View) Apps(ctx context.Context) ([]App, error) {
	return apps(ctx, v.db, `apps.removed_at IS NULL AND `+coveredByToken, v.by)
}

// AppsOfProject returns the ones of the project with an ID, if it is covered.
func (v View) AppsOfProject(ctx context.Context, project string) ([]App, error) {
	return apps(ctx, v.db, `apps.removed_at IS NULL AND projects.id = ?2 AND `+coveredByToken, v.by, project)
}

// AppsNamed returns the only app that has a name in the project with a name, or none if
// there is no such app or if the project is not covered.
func (v View) AppsNamed(ctx context.Context, project, name string) ([]App, error) {
	return apps(ctx, v.db, `apps.removed_at IS NULL AND projects.removed_at IS NULL AND projects.name = ?2 AND apps.name = ?3 AND `+coveredByToken, v.by, project, name)
}

// App returns the app with a name of the project with an ID. It returns
// ErrNotFound if there is none, or if the project is not covered.
func (v View) App(ctx context.Context, project, name string) (App, error) {
	return findApp(ctx, v.db, `apps.removed_at IS NULL AND projects.id = ?2 AND apps.name = ?3 AND `+coveredByToken, v.by, project, name)
}

// App returns the app of the project with a name, or ErrNotFound if there is none. Its
// document is in outline: without the config files, the variables, the entrypoint and the
// command. Document returns the whole one.
func (c *ProjectChange) App(ctx context.Context, name string) (App, error) {
	return first(appsInOutline(ctx, c.tx, `apps.removed_at IS NULL AND projects.id = ? AND apps.name = ?`, c.Project.ID, name))
}

// Document returns the whole document of an app. It can take a while, and no other change
// can begin before this one ends.
func (c *ProjectChange) Document(ctx context.Context, of App) (app.Document, error) {
	return c.document(ctx, of.document)
}

// GivenDocument returns the whole document that an operation gives to its app, as Document
// does.
func (c *ProjectChange) GivenDocument(ctx context.Context, by Operation) (app.Document, error) {
	return c.document(ctx, by.document)
}

func (c *change) document(ctx context.Context, id int64) (app.Document, error) {
	documents, err := wholeDocuments(ctx, c.tx, id)
	if err != nil {
		return app.Document{}, err
	}
	return documents[id], nil
}

func findApp(ctx context.Context, db querier, condition string, args ...any) (App, error) {
	return first(apps(ctx, db, condition, args...))
}

// OperationsOfRevision returns the IDs of the operations with which an app ran a revision:
// the one that made it, and the ones that ran a job with it again, the newest first. The
// limit is of the second ones. It returns ErrNotFound if the app with the ID has no such
// revision, or if its project is not covered.
func (v View) OperationsOfRevision(ctx context.Context, appID string, number int64, limit int) ([]string, error) {
	var maker string
	err := v.db.QueryRowContext(ctx, `SELECT revisions.operation_id FROM revisions
		JOIN apps ON apps.id = revisions.app_id JOIN projects ON projects.id = apps.project_id
		WHERE revisions.app_id = ?2 AND revisions.number = ?3 AND `+coveredByToken, v.by, appID, number).Scan(&maker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := v.db.QueryContext(ctx, `SELECT operation_id FROM job_runs WHERE app_id = ? AND revision = ? ORDER BY id DESC LIMIT ?`, appID, number, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []string{maker}
	for rows.Next() {
		var operation string
		if err := rows.Scan(&operation); err != nil {
			return nil, err
		}
		found = append(found, operation)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// apps returns the ones of a condition, by project and by name, with their whole
// documents.
func apps(ctx context.Context, db querier, condition string, args ...any) ([]App, error) {
	found, err := appsInOutline(ctx, db, condition, args...)
	if err != nil {
		return nil, err
	}
	for i := range found { // each one has a document of its own
		documents, err := wholeDocuments(ctx, db, found[i].document)
		if err != nil {
			return nil, err
		}
		found[i].Document = documents[found[i].document]
	}
	return found, nil
}

func appsInOutline(ctx context.Context, db querier, condition string, args ...any) ([]App, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+appColumns+` FROM `+appTables+` WHERE `+condition+` ORDER BY projects.name, apps.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []App
	for rows.Next() {
		a, err := scanApp(rows.Scan)
		if err != nil {
			return nil, err
		}
		found = append(found, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// CreateApp reserves a name of the project for a new app on the machine whose
// certificate has a fingerprint, with the ports of its document, and starts the
// operation that creates it. The free ports are the ones that the app can have where
// the document leaves the choice to Nori. The entry in the audit log has the ID of
// the operation. Nobody wants a job to run once it ended. It returns ErrNameTaken if another app of the project has the name,
// ErrNotFound if the machine was removed, a VolumeElsewhereError if a volume of the
// document is on another machine, and a PortTakenError or ErrNoFreePort if the app
// cannot have its ports.
func (c *ProjectChange) CreateApp(ctx context.Context, name string, machine [sha256.Size]byte, document app.Document, free []int) (Operation, error) {
	id := newID()
	var machineID int64
	err := c.tx.QueryRowContext(ctx, `SELECT id FROM machines WHERE fingerprint = ? AND removed_at IS NULL`, machine[:]).Scan(&machineID)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	if err != nil {
		return Operation{}, err
	}
	added, err := changesRow(ctx, c.tx, `INSERT INTO apps (id, project_id, machine_id, name, should_run) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (project_id, name) WHERE removed_at IS NULL DO NOTHING`, id, c.Project.ID, machineID, name, !document.Job)
	if err != nil {
		return Operation{}, err
	}
	if !added {
		return Operation{}, ErrNameTaken
	}
	started, err := c.StartOperation(ctx, id, app.Create, &document)
	if err != nil {
		return Operation{}, err
	}
	if started, err = c.PlaceVolumes(ctx, started); err != nil {
		return Operation{}, err
	}
	return c.ReservePorts(ctx, started, free)
}
