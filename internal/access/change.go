package access

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// The modules that decide about something other than access reach the data only
// through View, Project, ChangeProject and ChangeInstallation. None of them has the
// store, so none can forget to ask whether an access token covers a project.

// RefusedError is how a module says that it decided not to make a change, so that
// the audit log has it as denied. Whoever asked receives only the reason.
type RefusedError struct{ Reason error }

func (e RefusedError) Error() string { return e.Reason.Error() }

// ErrProjectNotFound means that no project has the name that was given, or that
// the access token does not cover it. The caller never learns which.
var ErrProjectNotFound = errors.New("there is no project with this name, or the access token does not cover it")

// ReservedError means that an operation has a whole project, so that nothing else can
// change it: one that removes it, or an import that is downloading its images.
type ReservedError struct {
	Operation string // its ID
	why       string // for a person
}

func (e ReservedError) Error() string { return e.why }

// Is reports whether target is ErrReserved.
func (ReservedError) Is(target error) bool { return target == ErrReserved }

var (
	// ErrReserved is a ReservedError without the operation.
	ErrReserved = errors.New("an operation has the whole project")
	// ErrPartlyRemoved means that a machine removed something of a project, or nobody
	// knows whether it did, and that no operation is removing the rest.
	ErrPartlyRemoved = errors.New("the project was removed in part, so nothing can change it. Remove it again to go on with the rest")
)

// View returns what an access token covers. Every permission can read it.
func (c *Control) View(by Identity) store.View { return c.store.View(by.accessTokenID) }

// Project returns the project with a name, to read something of it. Every
// permission can. The target is what the audit log says that was read, if it was
// denied. It returns ErrProjectNotFound if there is none that the access
// token covers, as ChangeProject does.
func (c *Control) Project(ctx context.Context, by Identity, action, name, target string) (store.Project, error) {
	project, err := c.View(by).Project(ctx, name)
	if errors.Is(err, store.ErrProjectNotFound) {
		return store.Project{}, c.NotFound(ctx, by, action, target, ErrProjectNotFound)
	}
	return project, err
}

// InProject calls read with the project with a name and with what the access token covers,
// both as they were at one moment, as store.View.InProject does. It fails as Project does.
func (c *Control) InProject[T any](ctx context.Context, by Identity, action, name, target string, read func(store.View, store.Project) (T, error)) (T, error) {
	found, err := c.View(by).InProject(ctx, name, read)
	if errors.Is(err, store.ErrProjectNotFound) {
		return found, c.NotFound(ctx, by, action, target, ErrProjectNotFound)
	}
	return found, err
}

// ProjectNeeding returns the project with a name, as Project does, to read something
// of it that not every permission can. It returns a DeniedError, and records it in the
// audit log, if the permission is not enough.
func (c *Control) ProjectNeeding(ctx context.Context, by Identity, needs Permission, action, name, target string) (store.Project, error) {
	project, err := c.Project(ctx, by, action, name, target)
	if err != nil {
		return store.Project{}, err
	}
	if !by.Permission.includes(needs) {
		return store.Project{}, c.deny(ctx, by, action, target, by.deniedOverProject(needs))
	}
	return project, nil
}

// NotFound returns why, which says that something does not exist or that the access
// token does not cover it. If the access token covers only some projects, it records
// the attempt in the audit log, whether the thing exists or not: otherwise, how long
// the answer takes would tell which.
func (c *Control) NotFound(ctx context.Context, by Identity, action, target string, why error) error {
	if by.Scope.Installation {
		return why
	}
	return c.deny(ctx, by, action, target, why)
}

// ChangeProject makes a change to the project with a name, for a module that
// decides about what projects have. It needs a permission over that project. The
// target is what the audit log says that the change is about. The function change
// makes it and returns what it did, and it is added to the audit log in the same
// transaction, in which the access token is checked too. If the change starts an
// operation, the audit log says that it was accepted, and later how the operation
// ended.
//
// A request with a key makes the change only once. After that, change does not run,
// and this returns a RepeatedError, once the permission was checked again. What change
// returns is what the caller of the API receives, so whatever is shown only once
// comes later.
//
// A change that relaxes a protection of an app needs admin permission over the whole
// installation too.
//
// It returns ErrProjectNotFound if there is no such project that the access token
// covers, a DeniedError if the permission is not enough, a ReservedError if an
// operation has the whole project, ErrPartlyRemoved if the project can only be removed,
// and ErrUnauthenticated if
// the access token was revoked since it was authenticated. It records these in the
// audit log, and also a RefusedError that change returns, of which it returns the
// reason. It does not record ErrProjectNotFound for an access token that covers the
// whole installation, because then nothing was denied.
func (c *Control) ChangeProject[T any](ctx context.Context, by Identity, needs Permission, action, name, target string, change func(*store.ProjectChange) (T, error)) (T, error) {
	var result, nothing T
	err := c.store.ChangeProject(ctx, by.accessTokenID, name, by.entry(action, target, resultSuccess), func(open *store.ProjectChange) (err error) {
		if !by.Permission.includes(needs) {
			return RefusedError{by.deniedOverProject(needs)}
		}
		if result, err = once(ctx, by, open, func() (T, error) {
			if open.Project.Remover != "" {
				return nothing, RefusedError{ReservedError{open.Project.Remover, "the project is being removed, and nothing else can change it"}}
			}
			if open.Project.Importer != "" {
				return nothing, RefusedError{ReservedError{open.Project.Importer, "the project is being imported, and nothing else can change it before its images are downloaded"}}
			}
			if open.Project.PartlyRemoved {
				return nothing, RefusedError{ErrPartlyRemoved}
			}
			return change(open)
		}); err != nil {
			return err
		}
		return by.mayRelax(open.Relaxed())
	})
	if errors.Is(err, store.ErrProjectNotFound) {
		return nothing, c.NotFound(ctx, by, action, target, ErrProjectNotFound)
	}
	if err := c.recordRefusal(ctx, by, action, target, err); err != nil {
		return nothing, err
	}
	return result, nil
}

// mayRelax returns a RefusedError if a change to an app relaxes protections, and the
// access token does not allow that: an escape puts every project of the machine at risk
// (ADR 0007). ChangeProject asks it after any change, whatever started it, and only then
// is the change kept. So nothing that gives an app a document can forget to ask.
func (i Identity) mayRelax(relaxed app.Relaxed) error {
	if !relaxed.Any() || i.managesInstallation() {
		return nil
	}
	denied := i.deniedOverInstallation()
	denied.Relaxes = relaxed
	return RefusedError{denied}
}

// MayCancel returns a RefusedError if an operation gives an app a document that relaxes
// protections, and the access token does not allow that: canceling an operation needs
// what starting it needs. The document is nil if the operation gives none.
func (i Identity) MayCancel(document *app.Document) error {
	if document == nil || !document.Relaxed().Any() || i.managesInstallation() {
		return nil
	}
	denied := i.deniedOverInstallation()
	denied.Cancels = document.Relaxed()
	return RefusedError{denied}
}

// deniedOverProject says that the permission over a project is not enough.
func (i Identity) deniedOverProject(needs Permission) DeniedError {
	return DeniedError{Has: i.Permission, Needs: needs, OnlyProjects: !i.Scope.Installation}
}

// ChangeInstallation makes a change to what belongs to no project, as
// ChangeProject does to a project. It needs admin permission over the whole
// installation.
func (c *Control) ChangeInstallation[T any](ctx context.Context, by Identity, action, target string, change func(*store.InstallationChange) (T, error)) (T, error) {
	var result, nothing T
	if err := c.requireAdmin(ctx, by, action, target); err != nil {
		return nothing, err
	}
	err := c.store.ChangeInstallation(ctx, by.accessTokenID, by.entry(action, target, resultSuccess), func(open *store.InstallationChange) (err error) {
		result, err = once(ctx, by, open, func() (T, error) { return change(open) })
		return err
	})
	if err := c.recordRefusal(ctx, by, action, target, err); err != nil {
		return nothing, err
	}
	return result, nil
}

// Nothing is what a change returns if there is nothing to say of what it did.
type Nothing struct{}

// AskInstallation returns a DeniedError, and records it in the audit log, unless the
// access token has admin permission over the whole installation. It is for what needs
// that and changes nothing.
func (c *Control) AskInstallation(ctx context.Context, by Identity, action, target string) error {
	return c.requireAdmin(ctx, by, action, target)
}

// recordRefusal records in the audit log that a change was refused, if that is why
// it failed. It returns what the caller of the change receives.
func (c *Control) recordRefusal(ctx context.Context, by Identity, action, target string, err error) error {
	if repeated, ok := errors.AsType[RepeatedError](err); ok {
		document, err := c.store.DocumentOf(ctx, repeated.Used)
		if err != nil {
			return err
		}
		repeated.Used.Document = document
		return repeated
	}
	if errors.Is(err, store.ErrRevoked) {
		return c.deny(ctx, by, action, target, ErrUnauthenticated)
	}
	if refused, ok := errors.AsType[RefusedError](err); ok {
		return c.deny(ctx, by, action, target, refused.Reason)
	}
	return err
}
