package project

import (
	"context"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

var (
	// ErrDependencyGone means that an app depends on one that its project does not have
	// anymore. That can only be so after an operation was abandoned.
	ErrDependencyGone = errors.New("the app depends on one that the project does not have anymore, and nothing changed. Change what it depends on first")

	errDependsOnItself  = errors.New("an app cannot depend on itself")
	errNoSuchDependency = errors.New("the project has no app with this name")
	errNoHealthCheck    = errors.New("the app has no health check, neither one of its own nor one that its image is known to have, so nobody can say when it is healthy. Give it one first, or wait only until it started")
)

// awaitedBy returns the apps for which a machine waits before an operation starts its
// app. It runs in the transaction that accepts the operation, so that nothing can remove
// one of them from then on. If the operation gives the app a document, it returns an
// app.InvalidError if the app cannot depend on them.
func awaitedBy(ctx context.Context, change *store.ProjectChange, operation Operation) ([]app.Awaited, error) {
	document, starts := operation.Document, true
	switch operation.Action {
	case app.Create:
	case app.Change:
		starts = operation.App.ShouldRun
		if err := keepsHealthCheck(ctx, change, operation); err != nil {
			return nil, err
		}
	case app.Start, app.Restart:
		document = &operation.App.Document
	case app.Stop, app.Remove:
		return nil, nil
	}
	awaited := make([]app.Awaited, 0, len(document.Dependencies))
	for i, d := range document.Dependencies {
		found, err := awaitedApp(ctx, change, operation.App, d, starts)
		if invalid, ok := errors.AsType[app.InvalidError](err); ok {
			if operation.Document == nil {
				return nil, access.RefusedError{Reason: ErrDependencyGone}
			}
			invalid.Option = fmt.Sprintf("dependencies[%d].%s", i, invalid.Option)
			return nil, invalid
		}
		if err != nil {
			return nil, err
		}
		awaited = append(awaited, found)
	}
	if len(awaited) == 0 {
		return nil, nil
	}
	return awaited, checkCircle(ctx, change)
}

// awaitedApp returns the app of a dependency of another one. It returns an
// app.InvalidError about the dependency if there can be none like that.
func awaitedApp(ctx context.Context, change *store.ProjectChange, of store.App, d app.Dependency, starts bool) (app.Awaited, error) {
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
	// turn out not to exist, which only an operation that waits for it finds out.
	if running.Action == app.Remove || running.Action == app.Create && !starts {
		return app.Awaited{}, access.RefusedError{Reason: BusyError{What: "the app " + found.Name, Operation: running.ID}}
	}
	lacksCheck := lacksHealthCheck(found, found.Document) || running.Document != nil && lacksHealthCheck(found, *running.Document)
	if d.Until == app.UntilHealthy && lacksCheck {
		return app.Awaited{}, app.InvalidError{Option: "until", Reason: errNoHealthCheck}
	}
	return app.Awaited{ID: found.ID, Name: found.Name, Until: d.Until, ReadyTimeout: found.Document.ReadyTimeout, Operation: running.ID}, nil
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
	if !lacksHealthCheck(operation.App, *operation.Document) {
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
