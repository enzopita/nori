package project

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// An import is an operation that creates a project with all of its apps on one machine.
// Its first part downloads every image. Until that ended well, the project is only
// reserved: nothing else can change it, and the server forgets it if a download fails.
//
// Then each other part creates an app. They all go on at the same time, and the machine
// makes each one wait for the apps that it depends on. If one of those does not get where
// it has to, or if someone cancels the import, the machine still creates the app, and does
// not start it.
//
// A part that did not begin waits for its machine, because the import goes on when the
// machine is back. That is not so for any other operation.

// isOfImport reports whether an operation is a part of an import.
func isOfImport(operation Operation) bool {
	return operation.PartOf != "" && (operation.Action == app.Download || operation.Action == app.Create)
}

// goOnWithImport lets the machine begin the parts of an import that can begin now.
func (m *Manager) goOnWithImport(ctx context.Context, id string) {
	for complained := false; ; wait(ctx, retryInterval) {
		err := m.beginReady(ctx, id)
		switch {
		case err == nil:
			return
		case errors.Is(err, store.ErrNotFound) || ctx.Err() != nil:
			return // it ended
		case !complained:
			slog.Error("could not go on with an import", "operation", id, "error", err)
			complained = true
		}
	}
}

// beginReady lets the machine begin the parts of an import that can begin now, one after
// the other, so that an app never waits for one whose part the machine does not have. It
// can be called again if it fails, and returns store.ErrNotFound if the import ended.
func (m *Manager) beginReady(ctx context.Context, id string) error {
	whole, err := m.control.UnfinishedOperation(ctx, id)
	if err != nil {
		return err
	}
	ready := readyParts(whole)
	for i := range ready {
		part := ready[i]
		alone, err := m.control.UnfinishedOperation(ctx, part.ID) // which has the config files too
		if errors.Is(err, store.ErrNotFound) {
			continue // it ended
		}
		if err != nil {
			return err
		}
		offered := part
		offered.Document = alone.Document
		agent, allowed := m.allow(ctx, offered)
		if !allowed {
			continue
		}
		_ = m.work.Go(func(ctx context.Context) { m.follow(ctx, agent, part) }) //nolint:errcheck // the next connection follows it if the server is stopping
	}
	return nil
}

// readyParts returns the parts of an import that can begin now, each app after the ones
// that it depends on, with what the machine has to know of the other parts. That is always
// the same, because the machine can have heard it already.
func readyParts(whole Operation) []Operation {
	parts := withImages(inImportOrder(whole.Parts))
	download := downloadOf(parts)
	if download.EndedAt.IsZero() {
		if download.Allowed {
			return nil // the connection of its machine follows it
		}
		return []Operation{download}
	}
	byApp, creators := map[string]*Operation{}, map[string][]string{} // IDs of the parts that create a volume, by its ID
	for i := range parts {
		part := &parts[i]
		byApp[part.App.Name] = part
		for _, volume := range part.Volumes {
			if volume.Created && !slices.Contains(creators[volume.ID], part.ID) {
				creators[volume.ID] = append(creators[volume.ID], part.ID)
			}
		}
	}
	var ready []Operation
	for i := range parts {
		part := parts[i]
		if part.Allowed || !part.EndedAt.IsZero() {
			continue
		}
		for _, d := range part.Document.Dependencies {
			if other, found := byApp[d.App]; found { // which the plan checked too
				part.Awaited = append(part.Awaited, app.Awaited{
					ID: other.App.ID, Name: d.App, Until: d.Until, ReadyTimeout: other.Document.ReadyTimeout, Operation: other.ID,
				})
			}
		}
		for j := range part.Volumes {
			part.Volumes[j].Shared = len(creators[part.Volumes[j].ID]) > 1
		}
		ready = append(ready, part)
	}
	return ready
}

// inImportOrder returns a copy of the parts of an import with the download first, and then each app
// after the ones that it depends on.
func inImportOrder(parts []Operation) []Operation {
	needs := map[string][]string{}
	for i := range parts {
		if parts[i].Document == nil {
			continue
		}
		needed := make([]string, 0, len(parts[i].Document.Dependencies))
		for _, d := range parts[i].Document.Dependencies {
			needed = append(needed, d.App)
		}
		needs[parts[i].App.Name] = needed
	}
	order, err := app.InOrder(needs)
	if err != nil { // which no plan has
		return slices.Clone(parts)
	}
	return slices.SortedStableFunc(slices.Values(parts), func(a, b Operation) int {
		return cmp.Compare(slices.Index(order, a.App.Name), slices.Index(order, b.App.Name)) // the download has no app
	})
}

// downloadOf returns the part of an import that downloads the images. Every import has one.
func downloadOf(parts []Operation) Operation {
	return parts[slices.IndexFunc(parts, func(part Operation) bool { return part.Action == app.Download })]
}

// withImages gives each part of an import that creates an app the exact version of its
// image, once the machine downloaded it.
func withImages(parts []Operation) []Operation {
	for i := range parts {
		if parts[i].Document == nil {
			continue
		}
		if full, err := app.FullImage(parts[i].Document.Image); err == nil { // which the plan checked
			parts[i].Image = downloadOf(parts).Images[full]
		}
	}
	return parts
}

// endImport ends an import once its parts did, or once the images could not be downloaded.
// Then nothing of the project stays.
func endImport(ctx context.Context, whole *store.OperationChange) error {
	parts := whole.Operation.Parts
	download := downloadOf(parts)
	created := !slices.ContainsFunc(parts, func(part Operation) bool { return part.Action == app.Create && part.EndedAt.IsZero() })
	switch {
	case download.Result != app.Succeeded:
		if err := whole.UndoImport(ctx); err != nil {
			return err
		}
		return whole.End(ctx, app.Outcome{Result: download.Result, Reason: download.Reason})
	case created:
		return whole.End(ctx, outcomeOfImport(whole.Operation))
	case whole.Operation.CancelRequested && hasNothing(whole.Operation):
		return forgetImport(ctx, whole) // which the machine heard too late
	default:
		return nil
	}
}

// hasNothing reports whether the machine of an import has nothing of the project, and
// cannot begin to.
func hasNothing(whole Operation) bool {
	return !slices.ContainsFunc(whole.Parts, func(part Operation) bool {
		return part.Allowed && (part.Action == app.Create || part.EndedAt.IsZero())
	})
}

// forgetImport ends an import that someone cancelled, of which the machine has nothing.
func forgetImport(ctx context.Context, whole *store.OperationChange) error {
	if err := whole.UndoImport(ctx); err != nil {
		return err
	}
	return whole.End(ctx, app.Outcome{Result: app.Cancelled})
}

// outcomeOfImport is how an import goes or ended, from how its parts did, as combined says
// it for the other operations.
func outcomeOfImport(whole Operation) app.Outcome {
	var reasons []string
	parts := inImportOrder(whole.Parts)
	for i := range parts {
		switch {
		case parts[i].Reason == "":
		case parts[i].Action == app.Download:
			reasons = append(reasons, parts[i].Reason)
		default:
			reasons = append(reasons, parts[i].App.Name+": "+parts[i].Reason)
		}
	}
	outcome := combined(parts)
	outcome.Reason = app.Printable(together(reasons))
	if outcome.Result == app.Failed && whole.CancelRequested {
		outcome.Result = app.Cancelled
	}
	return outcome
}

// credentialsForImages returns the credentials that the project of an import has for the
// images that the operation downloads, by the registry. It fails as confidentialFor does.
func credentialsForImages(ctx context.Context, change *store.OperationChange) (map[string]app.RegistryCredential, error) {
	credentials := map[string]app.RegistryCredential{}
	for image := range change.Operation.Images {
		registry, err := app.RegistryOf(image)
		if err != nil {
			return nil, err
		}
		credential, found, err := credentialFor(ctx, change, registry)
		if err != nil {
			return nil, err
		}
		if found {
			credentials[registry] = credential
		}
	}
	return credentials, nil
}

// cancelImport cancels the import that an operation is, or is a part of, as Cancel does.
// It needs admin permission over the whole installation, as the import does. Nothing of
// the project stays if the machine did not begin to create an app. Otherwise the machine
// stops the job that runs and starts nothing else, and the apps stay for a person to go on
// with.
func (m *Manager) cancelImport(ctx context.Context, by access.Identity, found Operation) (Operation, error) {
	id := cmp.Or(found.PartOf, found.ID)
	cancelled, err := m.control.ChangeInstallation(ctx, by, access.ActionCancelOperation, found.App.Project.Name,
		func(change *store.InstallationChange) (Operation, error) {
			cancelled, err := change.ChangeOperation(ctx, id, func(change *store.OperationChange) error {
				if hasNothing(change.Operation) {
					return forgetImport(ctx, change)
				}
				return change.Cancel(ctx)
			})
			if errors.Is(err, store.ErrNotFound) {
				return Operation{}, access.RefusedError{Reason: ErrTooLate} // it ended
			}
			return cancelled, err
		})
	if errors.Is(err, ErrTooLate) {
		return Operation{}, m.whyTooLate(ctx, by, id, err)
	}
	if err != nil {
		return Operation{}, err
	}
	for i := range cancelled.Parts {
		if cancelled.Parts[i].Allowed { // any other one hears it when it begins
			m.tell(cancelled.Parts[i])
		}
	}
	return m.now(cancelled), nil
}
