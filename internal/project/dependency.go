package project

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

var (
	// ErrAppInUse means that an app cannot be removed. An AppInUseError says which ones
	// depend on it.
	ErrAppInUse = errors.New("other apps depend on the app, and nothing changed")
	// ErrDependencyGone means that an app depends on one that its project does not have
	// anymore. That can be so after an operation was abandoned, or after an import could not
	// create all of its apps.
	ErrDependencyGone = errors.New("the app depends on one that the project does not have anymore, and nothing changed. Create an app with that name, or change what this one depends on")

	errDependsOnItself  = errors.New("an app cannot depend on itself")
	errNoSuchDependency = errors.New("the project has no app with this name")
	errOnlyEndsWell     = errors.New("the app is a job, so another one can only wait until it ended well")
	errNeverEndsWell    = errors.New("the app is not a job, so it never ends well. Wait until it started or is healthy")
	errNoHealthCheck    = errors.New("the app has no health check, neither one of its own nor one that its image is known to have, so nobody can say when it is healthy. Give it one first, or wait only until it started")
)

// AppInUseError is ErrAppInUse with the names of the apps that depend on it, in their
// current revision or in an operation that did not end.
type AppInUseError struct{ Apps []string }

func (e AppInUseError) Error() string {
	return "these apps depend on the app, and nothing changed: " + strings.Join(e.Apps, ", ")
}

func (AppInUseError) Unwrap() error { return ErrAppInUse }

// awaitedBy returns the apps for which a machine waits before an operation starts its
// app. It runs in the transaction that accepts the operation, so that nothing can remove
// one of them from then on. If the operation gives the app another document, it returns
// an app.InvalidError if the app cannot depend on them, and a CannotGoBackError if that
// document is of an older revision.
func awaitedBy(ctx context.Context, change *store.ProjectChange, operation Operation) ([]app.Awaited, error) {
	document, starts := operation.Document, true
	switch operation.Action {
	case app.Create:
	case app.Change, app.GoBack:
		starts = operation.App.ShouldRun || operation.Run != 0
		if err := keepsHealthCheck(ctx, change, operation); err != nil {
			return nil, whyNotAwaited(operation, err)
		}
	case app.UpdateImage:
		starts = operation.App.ShouldRun
	case app.Start, app.Restart, app.Run:
		document = &operation.App.Document
	case app.Apply, app.ReplaceSecret:
		document, starts = &operation.App.Document, operation.App.ShouldRun
	case app.Stop, app.Remove, app.DeleteVolume, app.RemoveProject, app.Import, app.Download:
		return nil, nil
	}
	awaited := make([]app.Awaited, 0, len(document.Dependencies))
	for i, d := range document.Dependencies {
		found, err := awaitedApp(ctx, change, operation, d, starts)
		if invalid, ok := errors.AsType[app.InvalidError](err); ok {
			invalid.Option = fmt.Sprintf("dependencies[%d].%s", i, invalid.Option)
			if operation.Action == app.GoBack { // whose reason does not have the option
				invalid.Reason = fmt.Errorf("it depended on the app %s: %w", d.App, invalid.Reason)
			}
			err = invalid
		}
		if err != nil {
			return nil, whyNotAwaited(operation, err)
		}
		awaited = append(awaited, found)
	}
	if len(awaited) == 0 || !hasNewDocument(operation) {
		return awaited, nil
	}
	if err := checkCircle(ctx, change); err != nil {
		return nil, whyNotAwaited(operation, err)
	}
	return awaited, nil
}

// hasNewDocument reports whether an operation gives its app a document that the app does
// not have, so that what it depends on can be new too.
func hasNewDocument(operation Operation) bool {
	return operation.Document != nil && operation.Action != app.UpdateImage
}

// whyNotAwaited says of an app.InvalidError about the apps for which an operation waits
// what it means for whoever started that operation. Only someone who wrote a document can
// correct it.
func whyNotAwaited(operation Operation, err error) error {
	invalid, ok := errors.AsType[app.InvalidError](err)
	switch {
	case !ok:
		return err
	case operation.Action == app.GoBack:
		return cannotGoBack(operation.BackTo.Number, invalid.Reason)
	case !hasNewDocument(operation):
		return access.RefusedError{Reason: ErrDependencyGone}
	default:
		return invalid
	}
}

// awaitedApp returns the app of a dependency of the one of an operation, which starts it
// or not. It returns an app.InvalidError about the dependency if there can be none like
// that.
func awaitedApp(ctx context.Context, change *store.ProjectChange, operation Operation, d app.Dependency, starts bool) (app.Awaited, error) {
	of := operation.App
	if d.App == of.Name {
		return app.Awaited{}, app.InvalidError{Option: "app", Reason: errDependsOnItself}
	}
	found, err := change.App(ctx, d.App)
	if errors.Is(err, store.ErrNotFound) {
		return app.Awaited{}, app.InvalidError{Option: "app", Reason: errNoSuchDependency}
	}
	if err != nil {
		return app.Awaited{}, err
	}
	if found.Machine.Fingerprint != of.Machine.Fingerprint {
		return app.Awaited{}, app.InvalidError{Option: "app", Reason: fmt.Errorf(
			"the app is on the machine %s, and an app can only wait for the ones of its own machine", found.Machine.Name)}
	}
	running, err := change.UnfinishedOperation(ctx, found.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return app.Awaited{}, err
	}
	// An app that is being removed is as good as gone. One that is being created can still
	// turn out not to exist, until its container starts. Only an operation that waits for
	// it finds that out.
	if running.Action == app.Remove || running.Action == app.Create && !starts && !replaces(running) {
		return app.Awaited{}, access.RefusedError{Reason: BusyError{What: "the app " + found.Name, Operation: running.ID}}
	}
	if hasNewDocument(operation) && found.Document.Job != (d.Until == app.UntilEndedWell) {
		reason := errNeverEndsWell
		if found.Document.Job {
			reason = fmt.Errorf("%w: --depends-on %s=%s", errOnlyEndsWell, found.Name, app.UntilEndedWell)
		}
		return app.Awaited{}, app.InvalidError{Option: "until", Reason: reason}
	}
	awaited := app.Awaited{ID: found.ID, Name: found.Name, Until: d.Until, ReadyTimeout: found.Document.ReadyTimeout, Operation: running.ID}
	if found.Document.Job {
		number, result, err := change.LastEndedRun(ctx, found.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return app.Awaited{}, err
		}
		awaited.Run, awaited.EndedWell = number, result == app.Succeeded
		return awaited, nil
	}
	lacksCheck := lacksHealthCheck(found, found.Document) || willLackHealthCheck(running)
	// The check of an image can go with a change of that image. An operation without a new
	// document then learns it from the machine, because the dependency is not new.
	if hasNewDocument(operation) && d.Until == app.UntilHealthy && lacksCheck {
		return app.Awaited{}, app.InvalidError{Option: "until", Reason: errNoHealthCheck}
	}
	return awaited, nil
}

// checkCircle returns an app.InvalidError if apps of the project depend on each other,
// with all that was accepted until now.
func checkCircle(ctx context.Context, change *store.ProjectChange) error {
	dependents, err := change.Dependents(ctx)
	if err != nil {
		return err
	}
	needs := map[string][]string{}
	for _, d := range dependents {
		needs[d.App] = append(needs[d.App], d.On.App)
	}
	if _, err := app.InOrder(needs); err != nil {
		return app.InvalidError{Option: "dependencies", Reason: err}
	}
	return nil
}

// keepsHealthCheck returns an app.InvalidError if an operation takes the health check
// from an app while others wait until it is healthy.
func keepsHealthCheck(ctx context.Context, change *store.ProjectChange, operation Operation) error {
	if !willLackHealthCheck(operation) {
		return nil
	}
	dependents, err := change.Dependents(ctx)
	if err != nil {
		return err
	}
	for _, d := range dependents {
		if d.On == (app.Dependency{App: operation.App.Name, Until: app.UntilHealthy}) {
			return app.InvalidError{Option: "health_check", Reason: fmt.Errorf("the app %s waits until this one is healthy, so it needs a health check", d.App)}
		}
	}
	return nil
}

// lacksHealthCheck reports whether it is known that an app has no health check with a
// document. What an image has, its machine finds out once it has the image.
func lacksHealthCheck(a store.App, document app.Document) bool {
	if check := document.HealthCheck; check != nil {
		return check.Disabled
	}
	return a.Revision != nil && a.Revision.ImageLacksCheck && app.IsSameImage(document.Image, a.Document.Image)
}

// willLackHealthCheck reports whether it is known that an app has no health check once it
// has the document of an operation.
func willLackHealthCheck(operation Operation) bool {
	switch {
	case !hasNewDocument(operation): // a newer version of an image can have another check
		return false
	case operation.Action == app.GoBack && operation.Document.HealthCheck == nil:
		return operation.BackTo.ImageLacksCheck
	default:
		return lacksHealthCheck(operation.App, *operation.Document)
	}
}

// checkNotNeeded returns an AppInUseError if other apps depend on one.
func checkNotNeeded(ctx context.Context, change *store.ProjectChange, name string) error {
	dependents, err := change.Dependents(ctx)
	if err != nil {
		return err
	}
	var apps []string
	for _, d := range dependents {
		if d.On.App == name && (len(apps) == 0 || apps[len(apps)-1] != d.App) { // which are by name
			apps = append(apps, d.App)
		}
	}
	if len(apps) > 0 {
		return access.RefusedError{Reason: AppInUseError{apps}}
	}
	return nil
}
