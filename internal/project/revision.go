package project

import (
	"context"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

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
