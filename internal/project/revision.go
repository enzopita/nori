package project

import (
	"context"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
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

// CompareRevisions says what the revision to of an app has in another way than the
// revision from, by field. A field of the document has document before its name. It fails
// as Revision does.
func (m *Manager) CompareRevisions(ctx context.Context, by access.Identity, project, name string, from, to int64) ([]app.Difference, error) {
	found, err := m.find(ctx, by, access.ActionReadApp, project, name)
	if err != nil {
		return nil, err
	}
	before, err := m.revisionOf(ctx, by, found.ID, from)
	if err != nil {
		return nil, err
	}
	after, err := m.revisionOf(ctx, by, found.ID, to)
	if err != nil {
		return nil, err
	}
	differences, err := before.Document.Compare(after.Document)
	if err != nil {
		return nil, err
	}
	for i := range differences {
		differences[i].Field = "document." + differences[i].Field
	}
	if before.Image != after.Image {
		differences = append(differences, app.Difference{Field: "image", Before: before.Image, After: after.Image})
	}
	return differences, nil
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

// GoBack starts the operation that gives an app again what one of its older revisions
// had, with the exact version of its image, as ChangeApp does. It makes a new revision.
// It returns ErrRevisionNotFound if the app never had that one, and a CannotGoBackError
// if the app cannot be like it again.
func (m *Manager) GoBack(ctx context.Context, by access.Identity, project, name string, from Seen, to int64) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionAdmin, access.ActionGoBack, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != from {
				return Operation{}, OtherRevisionError{from, current}
			}
			old, err := revisionToGoBackTo(ctx, change, found, to)
			if err != nil {
				return Operation{}, err
			}
			started, err := change.StartGoingBack(ctx, found.ID, old)
			if err == nil && old.Document.Is(found.Document) && old.Image == found.Revision.Image {
				return change.EndAtOnce(ctx, started)
			}
			return started, err
		})
}

// UpdateImage starts the operation that gives an app the version that the name of its
// image has now, as ChangeApp does. It makes a new revision, unless the app has that
// version already, which only its machine finds out.
func (m *Manager) UpdateImage(ctx context.Context, by access.Identity, project, name string, from Seen) (Operation, error) {
	return m.changeApp(ctx, by, access.PermissionAdmin, access.ActionUpdateImage, project, name,
		func(ctx context.Context, change *store.ProjectChange, found store.App) (Operation, error) {
			if current := seenOf(found); current != from {
				return Operation{}, OtherRevisionError{from, current}
			}
			return change.StartOperation(ctx, found.ID, app.UpdateImage, &found.Document)
		})
}

// revisionToGoBackTo returns a revision of an app, or why the app cannot go back to it.
//
// Everything that keeps an app from being like an old revision is checked here, before
// the operation starts. What a revision names can be gone since, and something else can
// have its name now, so whatever has an ID is looked for by the ID that the revision
// recorded, which is of the operation that made it. A reason becomes a
// CannotGoBackError, inside of an access.RefusedError for the audit log.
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
		return store.WholeRevision{}, access.RefusedError{Reason: CannotGoBackError{number, err}}
	}
	return old, nil
}
