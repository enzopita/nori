package project

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/store"
)

// ErrRevisionNotFound means that an app has no revision with a number.
var ErrRevisionNotFound = errors.New("the app has no revision with this number")

// Revisions returns every revision of an app of the project with a name, by number. It
// returns access.ErrProjectNotFound if there is no such project that the access token
// covers, and ErrAppNotFound if the project has no such app.
func (m *Manager) Revisions(ctx context.Context, by access.Identity, project, name string) ([]store.MadeRevision, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return nil, err
	}
	return m.control.View(by).Revisions(ctx, found.ID)
}

// Revision returns the revision of an app with a number. It fails as Revisions does, and
// with ErrRevisionNotFound if the app has none like that.
func (m *Manager) Revision(ctx context.Context, by access.Identity, project, name string, number int64) (store.WholeRevision, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return store.WholeRevision{}, err
	}
	return m.revisionOf(ctx, by, found.ID, number)
}

func (m *Manager) revisionOf(ctx context.Context, by access.Identity, appID string, number int64) (store.WholeRevision, error) {
	found, err := m.control.View(by).Revision(ctx, appID, number)
	if errors.Is(err, store.ErrNotFound) {
		return store.WholeRevision{}, ErrRevisionNotFound
	}
	if err != nil {
		return store.WholeRevision{}, err
	}
	return found, nil
}

// Differences are what two revisions of an app do not have in the same way.
type Differences struct {
	Fields  []app.Difference   // the ones of the document by name, and then the image
	Volumes []VolumeDifference // by folder
}

// VolumeDifference is a folder of the app where two revisions do not have the same volume.
type VolumeDifference struct {
	Folder        string
	Before, After *store.PlacedVolume // nil in the revision that has none there
}

// CompareRevisions says what the revision to of an app has in another way than the
// revision from. A field of the document has document before its name. It fails as Revision
// does.
func (m *Manager) CompareRevisions(ctx context.Context, by access.Identity, project, name string, from, to int64) (Differences, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return Differences{}, err
	}
	defer memory.GiveBackSoon() // each document can have megabytes, and the answer almost nothing
	before, err := m.revisionOf(ctx, by, found.ID, from)
	if err != nil {
		return Differences{}, err
	}
	after, err := m.revisionOf(ctx, by, found.ID, to)
	if err != nil {
		return Differences{}, err
	}
	differences, err := before.Document.Compare(after.Document)
	if err != nil {
		return Differences{}, err
	}
	for i := range differences {
		differences[i].Field = "document." + differences[i].Field
	}
	if before.Image != after.Image {
		differences = append(differences, app.Difference{Field: "image", Before: before.Image, After: after.Image})
	}
	return Differences{Fields: differences, Volumes: compareVolumes(before.Volumes, after.Volumes)}, nil
}

// compareVolumes says in which folders two revisions do not have the same volume.
func compareVolumes(before, after []store.RevisionVolume) []VolumeDifference {
	byFolder := map[string]*VolumeDifference{}
	at := func(folder string) *VolumeDifference {
		if byFolder[folder] == nil {
			byFolder[folder] = &VolumeDifference{Folder: folder}
		}
		return byFolder[folder]
	}
	ids := map[string]string{} // by folder
	for _, v := range before {
		at(v.Folder).Before = &v.PlacedVolume
		ids[v.Folder] = v.ID
	}
	for _, v := range after {
		if ids[v.Folder] == v.ID {
			delete(byFolder, v.Folder)
			continue
		}
		at(v.Folder).After = &v.PlacedVolume
	}
	differences := make([]VolumeDifference, 0, len(byFolder))
	for _, folder := range slices.Sorted(maps.Keys(byFolder)) {
		differences = append(differences, *byFolder[folder])
	}
	return differences
}

// ErrCannotGoBack means that an app has a revision, and cannot be like it again. A
// CannotGoBackError says why.
var ErrCannotGoBack = errors.New("the app cannot go back to this revision, and nothing changed")

// CannotGoBackError is ErrCannotGoBack with the reason.
type CannotGoBackError struct {
	Revision int64
	Reason   error
}

func (e CannotGoBackError) Error() string {
	return fmt.Sprintf("the app cannot go back to its revision %d, and nothing changed: %s", e.Revision, e.Reason)
}

func (CannotGoBackError) Unwrap() error { return ErrCannotGoBack }

// cannotGoBack refuses to make an app like a revision again, for a reason that the audit
// log has too.
func cannotGoBack(revision int64, reason error) error {
	return access.RefusedError{Reason: CannotGoBackError{revision, reason}}
}

// GoBack starts the operation that gives an app again what one of its older revisions
// had, with the exact version of its image, as ChangeApp does. It makes a new revision.
// It returns ErrRevisionNotFound if the app never had that one, and a CannotGoBackError
// if the app cannot be like it again.
func (m *Manager) GoBack(ctx context.Context, by access.Identity, project, name string, from Seen, to int64) (StartedChange, error) {
	// As in CreateApp, the caller learns what this found only if they can change the app.
	ports, unusable := m.portsForChange(ctx, by, project, name, func(found store.App) (app.Document, error) {
		old, err := m.control.View(by).Revision(ctx, found.ID, to)
		if err != nil {
			return app.Document{}, err
		}
		return old.Document, nil
	})
	return m.changeApp(ctx, by, app.GoBack, access.ActionGoBack, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != from {
				return Operation{}, OtherRevisionError{from, current}
			}
			old, err := revisionToGoBackTo(ctx, change, found, to)
			if err != nil {
				return Operation{}, err
			}
			started, err := change.StartGoingBack(ctx, found.ID, old)
			if err != nil {
				return Operation{}, err
			}
			same, err := isLike(ctx, change, found, old)
			if err != nil {
				return Operation{}, err
			}
			if same {
				return change.EndAtOnce(ctx, started)
			}
			if unusable != nil {
				return Operation{}, unusable
			}
			// None was deleted, so each name still means the secret that the revision had.
			err = useSecrets(ctx, change, started)
			if invalid, ok := errors.AsType[app.InvalidError](err); ok {
				return Operation{}, cannotGoBack(to, invalid.Reason)
			}
			if err != nil {
				return Operation{}, err
			}
			if started, err = change.PlaceVolumesOf(ctx, started, old); err != nil {
				return Operation{}, err
			}
			started, refusal, err := ports.reserve(ctx, change, by, started)
			if refusal != nil {
				return Operation{}, cannotGoBack(to, whyNotItsPorts(refusal))
			}
			return started, err
		})
}

// whyNotItsPorts says why an app cannot have the ports of an older revision, which nobody
// sees in the answer.
func whyNotItsPorts(refusal error) error {
	inUse, ok := errors.AsType[PortInUseError](refusal)
	if !ok || inUse.Port == 0 {
		return refusal
	}
	return fmt.Errorf("it had the port %d of the machine, and %w", inUse.Port, inUse.Reason)
}

// UpdateImage starts the operation that gives an app the version that the name of its
// image has now, as ChangeApp does. It makes a new revision, unless the app has that
// version already, which only its machine finds out.
func (m *Manager) UpdateImage(ctx context.Context, by access.Identity, project, name string, from Seen) (StartedChange, error) {
	return m.changeApp(ctx, by, app.UpdateImage, access.ActionUpdateImage, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != from {
				return Operation{}, OtherRevisionError{from, current}
			}
			started, err := change.StartImageUpdate(ctx, found)
			if err != nil {
				return Operation{}, err
			}
			if err := useSecrets(ctx, change, started); err != nil {
				return Operation{}, err
			}
			return change.PlaceVolumes(ctx, started)
		})
}

// isLike reports whether an app is already as one of its revisions made it.
func isLike(ctx context.Context, change *store.ProjectChange, a store.App, old store.WholeRevision) (bool, error) {
	if old.Image != a.Revision.Image || !hasVolumes(a, old.Volumes) {
		return false, nil
	}
	if old.Number == a.Revision.Number {
		return true, nil
	}
	has, err := change.Document(ctx, a)
	if err != nil {
		return false, err
	}
	return old.Document.Is(has), nil
}

// hasVolumes reports whether an app has exactly the volumes of a revision.
func hasVolumes(a store.App, volumes []store.RevisionVolume) bool {
	return slices.EqualFunc(a.Volumes, volumes, func(now store.PlacedVolume, old store.RevisionVolume) bool {
		return now.ID == old.ID && now.Folder == old.Folder
	})
}

// revisionToGoBackTo returns a revision of an app, or why the app cannot go back to it.
//
// Everything that keeps an app from being like an old revision is checked here, before
// the operation starts. What a revision names can be gone since, and something else can
// have its name now, so whatever has an ID is looked for by the ID that the revision
// recorded, which is of the operation that made it. Each reason goes with cannotGoBack.
//
// Two reasons come later, because an operation has to have what it gives to an app: GoBack
// finds that a port is not free, and awaitedBy that the app cannot depend on another one.
func revisionToGoBackTo(ctx context.Context, change *store.ProjectChange, of store.App, number int64) (store.WholeRevision, error) {
	old, err := change.Revision(ctx, of.ID, number)
	if errors.Is(err, store.ErrNotFound) {
		return store.WholeRevision{}, ErrRevisionNotFound
	}
	if err != nil {
		return store.WholeRevision{}, err
	}
	// An older version of Nori can have accepted what this one does not.
	if err := old.Document.Check(); err != nil {
		return store.WholeRevision{}, cannotGoBack(number, err)
	}
	for _, volume := range old.Volumes {
		if volume.Deleted {
			gone := fmt.Errorf("the volume %s, which it had in %s, was deleted with its data", volume.Name, volume.Folder)
			return store.WholeRevision{}, cannotGoBack(number, gone)
		}
	}
	for _, secret := range old.Secrets {
		if secret.Deleted {
			return store.WholeRevision{}, cannotGoBack(number, fmt.Errorf("the secret %s, which it used, was deleted", secret.Name))
		}
	}
	return old, nil
}
