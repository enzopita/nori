package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Volume is what the store keeps of a volume.
type Volume struct {
	ID      string // set by the store, and never the one of another volume
	Name    string // no other volume of the project has it at the same time
	Project app.Project
	Machine Machine
	// Apps are the names of the apps that use it: the ones whose current revision has
	// it, and the ones whose operation, which did not end, gives it to them.
	Apps []string
	// LastUse is of the app that used it last, if none does now. It is nil otherwise.
	LastUse *VolumeUse
}

// VolumeUse says which app used a volume, and when it stopped.
type VolumeUse struct {
	App   string // the name that it has or had
	AppID string
	Until time.Time
}

// VolumeName says which volume it is.
type VolumeName struct{ ID, Name string }

// PlacedVolume is a volume in a folder of an app.
type PlacedVolume struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	Created   bool   `json:"created"`    // whether the operation created the volume
	FromImage bool   `json:"from_image"` // whether it is there only because the image keeps data in the folder
	// Shared says that other parts of the same import create the volume too. It is known only
	// while the operation is given to the machine.
	Shared bool `json:"-"`
}

// placedVolumes are the volumes of the operation whose ID follows, in JSON. An app
// has the ones of the operation that made its revision.
const placedVolumes = `SELECT json_group_array(json_object('id', volumes.id, 'name', volumes.name, 'folder', operation_volumes.folder,
		'created', json(iif(operation_volumes.created, 'true', 'false')), 'from_image', json(iif(operation_volumes.from_image, 'true', 'false')))
		ORDER BY operation_volumes.folder)
	FROM operation_volumes JOIN volumes ON volumes.id = operation_volumes.volume_id WHERE operation_volumes.operation_id = `

// volumeUses are the times that an app used a volume, until a moment that is NULL if
// it still does. An app uses the volumes of its current revision, and an operation
// that did not end uses the ones that it gives to its app. A change that did not stay
// made no revision, and its app had the volumes only until it ended. That is so if it
// began to go back, whether that worked or not, and perhaps if it was abandoned. Any
// other one ended before the app had them.
const volumeUses = `SELECT operation_volumes.volume_id, apps.id AS app_id, apps.name AS app, operations.created_at AS since, CASE
			WHEN operations.ended_at IS NULL THEN NULL
			WHEN revisions.number IS NULL THEN operations.ended_at
			ELSE coalesce((SELECT min(later.created_at) FROM revisions AS later WHERE later.app_id = apps.id AND later.number > revisions.number), apps.removed_at)
		END AS until
	FROM operation_volumes
	JOIN operations ON operations.id = operation_volumes.operation_id
	JOIN apps ON apps.id = operations.app_id
	LEFT JOIN revisions ON revisions.operation_id = operations.id
	WHERE operations.ended_at IS NULL OR revisions.number IS NOT NULL OR operations.result = '` + string(app.Abandoned) + `'
		OR EXISTS (SELECT 1 FROM json_each(operations.steps) WHERE value ->> 'step' = '` + string(app.GoingBack) + `')`

const (
	volumeColumns = `volumes.id, volumes.name, projects.id, projects.name, projects.id_range,
		machines.name, machines.fingerprint, machines.architecture,
		(SELECT json_group_array(DISTINCT uses.app ORDER BY uses.app) FROM (` + volumeUses + `) AS uses
			WHERE uses.volume_id = volumes.id AND uses.until IS NULL),
		(SELECT json_object('app', uses.app, 'app_id', uses.app_id, 'until', uses.until) FROM (` + volumeUses + `) AS uses
			WHERE uses.volume_id = volumes.id ORDER BY uses.until DESC NULLS FIRST, uses.since DESC LIMIT 1)`
	volumeTables = `volumes JOIN projects ON projects.id = volumes.project_id JOIN machines ON machines.id = volumes.machine_id`
)

func scanVolume(scan func(...any) error) (Volume, error) {
	var v Volume
	var apps string
	var last sql.NullString // missing if no app ever used it
	if err := scan(&v.ID, &v.Name, &v.Project.ID, &v.Project.Name, &v.Project.IDRange,
		&v.Machine.Name, (*scannedFingerprint)(&v.Machine.Fingerprint), &v.Machine.Architecture, &apps, &last); err != nil {
		return Volume{}, err
	}
	if err := json.Unmarshal([]byte(apps), &v.Apps); err != nil {
		return Volume{}, err
	}
	if !last.Valid {
		return v, nil
	}
	var use struct {
		App   string `json:"app"`
		AppID string `json:"app_id"`
		Until *int64 `json:"until"` // nil if an app still uses it
	}
	if err := json.Unmarshal([]byte(last.String), &use); err != nil {
		return Volume{}, err
	}
	if use.Until != nil {
		v.LastUse = &VolumeUse{App: use.App, AppID: use.AppID, Until: time.Unix(*use.Until, 0).UTC()}
	}
	return v, nil
}

// Volumes returns every volume that is covered and was not deleted, by project and by
// name.
func (v View) Volumes(ctx context.Context) ([]Volume, error) {
	return volumes(ctx, v.db, coveredByToken, v.by)
}

// Volume returns the volume with a name of the project with an ID. It returns
// ErrNotFound if there is none, or if the project is not covered.
func (v View) Volume(ctx context.Context, project, name string) (Volume, error) {
	return findVolume(ctx, v.db, `projects.id = ?2 AND volumes.name = ?3 AND `+coveredByToken, v.by, project, name)
}

// Volume returns the volume of the project with a name, or ErrNotFound if there is
// none.
func (c *ProjectChange) Volume(ctx context.Context, name string) (Volume, error) {
	return findVolume(ctx, c.tx, `projects.id = ? AND volumes.name = ?`, c.Project.ID, name)
}

func findVolume(ctx context.Context, db querier, condition string, args ...any) (Volume, error) {
	found, err := volumes(ctx, db, condition, args...)
	if err != nil {
		return Volume{}, err
	}
	if len(found) == 0 {
		return Volume{}, ErrNotFound
	}
	return found[0], nil
}

// volumes returns the ones that were not deleted, among those of a condition.
func volumes(ctx context.Context, db querier, condition string, args ...any) ([]Volume, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+volumeColumns+` FROM `+volumeTables+`
		WHERE volumes.removed_at IS NULL AND `+condition+` ORDER BY projects.name, volumes.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Volume
	for rows.Next() {
		volume, err := scanVolume(rows.Scan)
		if err != nil {
			return nil, err
		}
		found = append(found, volume)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// VolumeElsewhereError means that a volume with the name is on another machine than
// the app.
type VolumeElsewhereError struct{ Volume, Machine string } // names

func (e VolumeElsewhereError) Error() string {
	return fmt.Sprintf("the volume %s is on the machine %s", e.Volume, e.Machine)
}

// BusyVolumeError means that an operation that did not end is creating or deleting a
// volume, so that nothing else can use it.
type BusyVolumeError struct {
	Volume    string // its name
	Operation string // ID of the operation
}

func (e BusyVolumeError) Error() string {
	return fmt.Sprintf("the operation %s has the volume %s", e.Operation, e.Volume)
}

const (
	// volumeCreator is the ID of the operation that is creating a volume, or of the one that
	// it is a part of, or NULL. Once an operation runs a job, the volume stays however that
	// ends, so it is created.
	volumeCreator = `(SELECT coalesce(operations.part_of, operations.id) FROM operation_volumes JOIN operations ON operations.id = operation_volumes.operation_id
		WHERE operation_volumes.volume_id = volumes.id AND operation_volumes.created AND operations.ended_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM json_each(operations.steps) WHERE value ->> 'step' = '` + string(app.RunningJob) + `') LIMIT 1)`
	// volumeDeleter is the ID of the operation that is deleting a volume, or NULL.
	volumeDeleter = `(SELECT id FROM operations WHERE volume_id = volumes.id AND ended_at IS NULL)`
)

// PlaceVolumes gives an operation that this change started the volumes of its document,
// and returns it with them. Its app uses them from now on. It creates the ones that the
// project does not have. In a folder where the document has nothing, the app keeps the
// volume that it got there because of an image. The parts of one import can share a new
// volume, and then each one can create it. It returns a VolumeElsewhereError if one
// is on another machine than the app, and a BusyVolumeError if another operation is
// creating or deleting one.
func (c *ProjectChange) PlaceVolumes(ctx context.Context, operation Operation) (Operation, error) {
	placed := make([]PlacedVolume, 0, len(operation.Document.Volumes))
	created := map[string]bool{} // by ID, because an app can have the same one twice
	for _, wanted := range operation.Document.Volumes {
		volume := PlacedVolume{Name: wanted.Name, Folder: wanted.Folder}
		var machine, busy string
		var sameMachine bool
		err := c.tx.QueryRowContext(ctx, `SELECT volumes.id, machines.name, machines.id = (SELECT machine_id FROM apps WHERE id = ?),
				coalesce(`+volumeCreator+`, `+volumeDeleter+`, '')
			FROM `+volumeTables+` WHERE volumes.project_id = ? AND volumes.name = ? AND volumes.removed_at IS NULL`,
			operation.App.ID, c.Project.ID, wanted.Name).Scan(&volume.ID, &machine, &sameMachine, &busy)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			volume.ID = newID()
			created[volume.ID] = true
			if err := addVolume(ctx, c.tx, volume, operation.App); err != nil {
				return Operation{}, err
			}
		case err != nil:
			return Operation{}, err
		case !sameMachine:
			return Operation{}, VolumeElsewhereError{Volume: wanted.Name, Machine: machine}
		case busy != "" && busy == c.partOf:
			created[volume.ID] = true
		case busy != "":
			return Operation{}, BusyVolumeError{Volume: wanted.Name, Operation: busy}
		}
		volume.Created = created[volume.ID]
		placed = append(placed, volume)
	}
	ofImages, err := c.volumesOfImages(ctx, operation.App.ID)
	if err != nil {
		return Operation{}, err
	}
	for _, volume := range ofImages {
		if operation.Document.Fills(volume.Folder) {
			continue
		}
		if volume.deleter != "" {
			return Operation{}, BusyVolumeError{Volume: volume.Name, Operation: volume.deleter}
		}
		placed = append(placed, volume.PlacedVolume)
	}
	for _, volume := range placed {
		if err := useVolume(ctx, c.tx, operation.ID, volume); err != nil {
			return Operation{}, err
		}
	}
	return findOperation(ctx, c.tx, `operations.id = ?`, operation.ID)
}

// PlaceVolumesOf gives an operation that this change started exactly the volumes that its
// app had in an older revision, and returns it with them. The caller knows that none was
// deleted. It returns a BusyVolumeError if another operation is deleting one.
func (c *ProjectChange) PlaceVolumesOf(ctx context.Context, operation Operation, old WholeRevision) (Operation, error) {
	for _, volume := range old.Volumes {
		var deleter sql.NullString
		if err := c.tx.QueryRowContext(ctx, `SELECT `+volumeDeleter+` FROM volumes WHERE id = ?`, volume.ID).Scan(&deleter); err != nil {
			return Operation{}, err
		}
		if deleter.Valid {
			return Operation{}, BusyVolumeError{Volume: volume.Name, Operation: deleter.String}
		}
		volume.Created = false
		if err := useVolume(ctx, c.tx, operation.ID, volume.PlacedVolume); err != nil {
			return Operation{}, err
		}
	}
	return findOperation(ctx, c.tx, `operations.id = ?`, operation.ID)
}

// volumeOfImage is a volume that an app got only because an image keeps data in the
// folder.
type volumeOfImage struct {
	PlacedVolume
	deleter string // ID of the operation that is deleting it, or empty
}

// volumesOfImages returns the ones of an app that still exist, whatever image it has
// now: the last one of each folder, of any revision.
func (c *ProjectChange) volumesOfImages(ctx context.Context, appID string) ([]volumeOfImage, error) {
	rows, err := c.tx.QueryContext(ctx, `SELECT volumes.id, volumes.name, operation_volumes.folder, coalesce(`+volumeDeleter+`, ''), max(revisions.number)
		FROM revisions
		JOIN operation_volumes ON operation_volumes.operation_id = revisions.operation_id
		JOIN volumes ON volumes.id = operation_volumes.volume_id
		WHERE revisions.app_id = ? AND operation_volumes.from_image AND volumes.removed_at IS NULL
		GROUP BY operation_volumes.folder`, appID) // SQLite takes the other columns from the row that has the max
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []volumeOfImage
	for rows.Next() {
		var volume volumeOfImage
		volume.FromImage = true
		var revision int64
		if err := rows.Scan(&volume.ID, &volume.Name, &volume.Folder, &volume.deleter, &revision); err != nil {
			return nil, err
		}
		found = append(found, volume)
	}
	return found, rows.Err()
}

// addVolume adds a volume to the project of an app, on the machine of that app.
func addVolume(ctx context.Context, tx *sql.Tx, volume PlacedVolume, of App) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO volumes (id, project_id, machine_id, name)
		SELECT ?, project_id, machine_id, ? FROM apps WHERE id = ?`, volume.ID, volume.Name, of.ID)
	return err
}

// useVolume records that an operation puts a volume in a folder of its app.
func useVolume(ctx context.Context, tx *sql.Tx, operation string, volume PlacedVolume) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO operation_volumes (operation_id, folder, volume_id, created, from_image) VALUES (?, ?, ?, ?, ?)`,
		operation, volume.Folder, volume.ID, volume.Created, volume.FromImage)
	return err
}

// UsedVolumeError means that apps use a volume, which cannot be deleted then.
type UsedVolumeError struct{ Apps []string } // names

func (e UsedVolumeError) Error() string { return fmt.Sprintf("the apps %v use the volume", e.Apps) }

// DeleteVolume starts the operation that deletes a volume, which this transaction
// read. It returns a UsedVolumeError if an app uses the volume, and a BusyVolumeError
// if another operation is deleting it.
func (c *ProjectChange) DeleteVolume(ctx context.Context, volume Volume) (Operation, error) {
	if len(volume.Apps) > 0 {
		return Operation{}, UsedVolumeError{volume.Apps}
	}
	var busy sql.NullString
	if err := c.tx.QueryRowContext(ctx, `SELECT `+volumeDeleter+` FROM volumes WHERE id = ?`, volume.ID).Scan(&busy); err != nil {
		return Operation{}, err
	}
	if busy.Valid {
		return Operation{}, BusyVolumeError{Volume: volume.Name, Operation: busy.String}
	}
	id := newID()
	if _, err := c.tx.ExecContext(ctx, `INSERT INTO operations (id, volume_id, action, document, steps, result, reason, created_at)
		VALUES (?, ?, ?, 'null', '[]', ?, '', unixepoch())`, id, volume.ID, app.DeleteVolume, app.Running); err != nil {
		return Operation{}, err
	}
	return c.accept(ctx, id)
}

// RemoveDeletedVolume removes the volume that the operation deleted, whose name
// another one can then have.
func (c *OperationChange) RemoveDeletedVolume(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE volumes SET removed_at = unixepoch() WHERE id = ?`, c.Operation.Deletes.ID)
	return err
}

// RemoveCreatedVolumes removes the volumes that the operation created. No other
// operation uses them, because none can before this one ends or runs a job. If its machine
// takes back that the job ran, the ones that others use stay.
func (c *OperationChange) RemoveCreatedVolumes(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE volumes SET removed_at = unixepoch()
		WHERE id IN (SELECT volume_id FROM operation_volumes WHERE operation_id = ?1 AND created)
			AND id NOT IN (SELECT volume_id FROM operation_volumes WHERE operation_id <> ?1)`, c.Operation.ID)
	return err
}

// AddDataVolumes records the volumes that the machine created because the image keeps
// data in these folders. A folder where the app already has a volume is not one of them.
// They are of the operation that made the revision, which for one that applies it again is
// an older one.
func (c *OperationChange) AddDataVolumes(ctx context.Context, folders []string) error {
	of, made, placed := c.Operation.App, c.Operation.ID, c.Operation.Volumes
	if c.Operation.Action == app.Apply {
		made, placed = of.Revision.Operation, of.Volumes
	}
	for _, folder := range folders {
		if slices.ContainsFunc(placed, func(v PlacedVolume) bool { return v.Folder == folder }) {
			continue
		}
		volume := PlacedVolume{ID: app.DataVolume(made, folder), Folder: folder, Created: true, FromImage: true}
		var err error
		if volume.Name, err = c.freeVolumeName(ctx, of.Name+"-"+path.Base(folder)); err != nil {
			return err
		}
		if err := addVolume(ctx, c.tx, volume, of); err != nil {
			return err
		}
		if err := useVolume(ctx, c.tx, made, volume); err != nil {
			return err
		}
	}
	return nil
}

// notInVolumeNames are the characters that a folder can have, and the name of a volume
// cannot.
var notInVolumeNames = regexp.MustCompile("[^A-Za-z0-9._-]+")

// freeVolumeName returns the first name that no volume of the project of the operation
// has: the one that is wanted, or one like it with a number.
func (c *OperationChange) freeVolumeName(ctx context.Context, wanted string) (string, error) {
	wanted = notInVolumeNames.ReplaceAllString(wanted, "-")
	for number := 1; ; number++ {
		suffix := ""
		if number > 1 {
			suffix = fmt.Sprintf("-%d", number)
		}
		name := wanted[:min(len(wanted), app.VolumeNameMaxLength-len(suffix))] + suffix
		var taken bool
		if err := c.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM volumes WHERE project_id = ? AND name = ? AND removed_at IS NULL)`,
			c.Operation.App.Project.ID, name).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
}
