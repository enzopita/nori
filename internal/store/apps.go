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
	// ChosenPorts are the ports of the machine that Nori chose for the app, by the one
	// of the container. The app has them until it is removed.
	ChosenPorts map[int]int
	Volumes     []PlacedVolume // the ones that it has with that document
	Revision    *Revision      // the current one, or nil while the app is being created
	// Unit is how the last operation that got to it left the unit of the app.
	Unit app.Unit
	// Changing is the action of the operation that did not end, or empty if there is
	// none.
	Changing app.Action
	// Removing says that a machine began to remove the whole project, or is about to.
	Removing bool
	// Outdated are the names of the secrets of which the app has an older value, until it is
	// applied again. It is empty while an operation gives the app the value that they have.
	Outdated []string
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

// appColumns are what scanApp reads, of appTables. There is no app if they are of an
// operation that is not about one, and no machine if it covers several.
const (
	appColumns = `coalesce(apps.id, ''), coalesce(apps.name, ''), projects.id, projects.name, projects.id_range,
		coalesce(machines.name, ''), coalesce(machines.fingerprint, zeroblob(32)), coalesce(machines.architecture, ''), coalesce(apps.should_run, FALSE),
		coalesce(revisions.document, (SELECT document FROM operations WHERE app_id = apps.id ORDER BY created_at DESC LIMIT 1), 'null'),
		(SELECT json_group_object(container_port, port) FROM ports WHERE app_id = apps.id AND chosen_by_nori),
		(` + placedVolumes + `coalesce(revisions.operation_id, (SELECT id FROM operations WHERE app_id = apps.id ORDER BY created_at DESC LIMIT 1))),
		revisions.number, revisions.image, revisions.tried_at, revisions.ready, revisions.image_has_check IS FALSE, revisions.operation_id, revisions.created_at,
		coalesce(apps.unit, ''), coalesce(apps.starts, apps.should_run, FALSE),
		coalesce((SELECT action FROM operations WHERE app_id = apps.id AND ended_at IS NULL), ''),
		coalesce((SELECT id FROM operations WHERE app_id = apps.id ORDER BY rowid DESC LIMIT 1), ''),
		` + projectRemover + ` IS NOT NULL OR ` + projectPartlyRemoved + `, ` + outdatedNames
	appTables = `apps
		JOIN projects ON projects.id = apps.project_id
		JOIN machines ON machines.id = apps.machine_id
		` + currentRevision
	currentRevision = `LEFT JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision`
)

func scanApp(scan func(...any) error, more ...any) (App, error) {
	var a App
	var document, ports, volumes, outdated string
	var number, triedAt, createdAt sql.NullInt64
	var image, operation sql.NullString
	var ready sql.NullBool
	var lacksCheck bool
	if err := scan(append([]any{
		&a.ID, &a.Name, &a.Project.ID, &a.Project.Name, &a.Project.IDRange, &a.Machine.Name, (*scannedFingerprint)(&a.Machine.Fingerprint),
		&a.Machine.Architecture, &a.ShouldRun, &document, &ports, &volumes, &number, &image, &triedAt, &ready, &lacksCheck, &operation, &createdAt,
		&a.Unit.Digest, &a.Unit.Starts, &a.Changing, &a.LastOperation, &a.Removing, &outdated,
	}, more...)...); err != nil {
		return App{}, err
	}
	if err := errors.Join(json.Unmarshal([]byte(document), &a.Document), json.Unmarshal([]byte(volumes), &a.Volumes)); err != nil {
		return App{}, fmt.Errorf("the document of the app %s is damaged: %w", a.ID, err)
	}
	if err := json.Unmarshal([]byte(outdated), &a.Outdated); err != nil {
		return App{}, fmt.Errorf("the secrets of the app %s are damaged: %w", a.ID, err)
	}
	if a.Changing.GivesAgain() {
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
	return a, nil
}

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

// App returns the app of the project with a name, or ErrNotFound if there is none.
func (c *ProjectChange) App(ctx context.Context, name string) (App, error) {
	return findApp(ctx, c.tx, `apps.removed_at IS NULL AND projects.id = ? AND apps.name = ?`, c.Project.ID, name)
}

func findApp(ctx context.Context, db querier, condition string, args ...any) (App, error) {
	found, err := apps(ctx, db, condition, args...)
	if err != nil {
		return App{}, err
	}
	if len(found) == 0 {
		return App{}, ErrNotFound
	}
	return found[0], nil
}

// OperationOfRevision returns the ID of the operation that made a revision of the app
// with an ID. It returns ErrNotFound if the app has no such revision, or if its
// project is not covered.
func (v View) OperationOfRevision(ctx context.Context, appID string, number int64) (string, error) {
	var operation string
	err := v.db.QueryRowContext(ctx, `SELECT revisions.operation_id FROM revisions
		JOIN apps ON apps.id = revisions.app_id JOIN projects ON projects.id = apps.project_id
		WHERE revisions.app_id = ?2 AND revisions.number = ?3 AND `+coveredByToken, v.by, appID, number).Scan(&operation)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return operation, nil
}

func apps(ctx context.Context, db querier, condition string, args ...any) ([]App, error) {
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
// the operation. It returns ErrNameTaken if another app of the project has the name,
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
	added, err := changesRow(ctx, c.tx, `INSERT INTO apps (id, project_id, machine_id, name, should_run) VALUES (?, ?, ?, ?, TRUE)
		ON CONFLICT (project_id, name) WHERE removed_at IS NULL DO NOTHING`, id, c.Project.ID, machineID, name)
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
