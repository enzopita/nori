package project

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// An operation that covers several machines has parts, which are operations too, each one
// about a machine or about an app, and so has an import, which importing.go is about. Each
// one goes on, ends and is abandoned as any other does. The operation that they belong to is
// never sent to a machine. It ends together with the last part.

// beginParts makes the machine of each part carry it out.
func (m *Manager) beginParts(whole Operation) {
	for i := range whole.Parts {
		m.begin(whole.Parts[i])
	}
}

// endWhole ends the operation that a part belongs to, once every part ended.
func endWhole(ctx context.Context, part *store.OperationChange) error {
	whole, err := part.Whole(ctx)
	if err != nil {
		return err
	}
	if whole.Operation.Action == app.Import {
		err := endImport(ctx, whole)
		part.RemovedApps = append(part.RemovedApps, whole.RemovedApps...)
		return err
	}
	outcome := combined(whole.Operation.Parts)
	if outcome.Result == app.Running {
		return nil
	}
	return end(ctx, whole, outcome)
}

// cancelParts cancels the parts of an operation that are in time for it. The others go on.
// It returns ErrTooLate if there is none.
func cancelParts(ctx context.Context, whole *store.OperationChange) error {
	inTime := false
	for i := range whole.Operation.Parts {
		part := &whole.Operation.Parts[i]
		if !part.EndedAt.IsZero() || replaces(*part) {
			continue
		}
		if err := whole.ChangePart(ctx, part.ID, func(change *store.OperationChange) error { return cancelUnfinished(ctx, change) }); err != nil {
			return err
		}
		inTime = true
	}
	if !inTime {
		return access.RefusedError{Reason: fmt.Errorf("%w: it began to change the container of each app that uses the secret", ErrTooLate)}
	}
	return nil
}

// now returns an operation with the result that it has at this moment, which is not
// always the one that the server keeps: nobody knows how a part goes whose machine the
// server cannot ask.
func (m *Manager) now(operation Operation) Operation {
	if operation.Action == app.Import {
		operation.Parts = withImages(inImportOrder(operation.Parts))
	} else {
		operation.Parts = slices.Clone(operation.Parts)
	}
	for i := range operation.Parts {
		operation.Parts[i] = m.now(operation.Parts[i])
	}
	if !operation.EndedAt.IsZero() {
		return operation
	}
	if operation.Action == app.Import {
		operation.Result = outcomeOfImport(operation).Result
		return operation
	}
	if len(operation.Parts) > 0 {
		outcome := combined(operation.Parts)
		operation.Result = outcome.Result
		if outcome.Result == app.Running {
			operation.Reason = outcome.Reason
		}
		return operation
	}
	if _, err := m.agents.Of(operation.App.Machine.Fingerprint); err != nil && (operation.Allowed || isOfImport(operation)) {
		operation.Result = app.Unknown
	}
	return operation
}

// placeOf says which part of an operation this is, for the reason of the whole one.
func placeOf(part Operation) string {
	if part.App.Name == "" {
		return "on " + part.App.Machine.Name
	}
	return "for " + part.App.Name + " on " + part.App.Machine.Name
}

// together puts the reasons of the parts of an operation one after the other. Each one can be
// a sentence, or several.
func together(reasons []string) string {
	var all strings.Builder
	for i, reason := range reasons {
		if i < len(reasons)-1 {
			reason = strings.TrimSuffix(reason, ".") + "; "
		}
		all.WriteString(reason)
	}
	return all.String()
}

// combined is how an operation goes or ended, from how its parts did. One part that nobody
// knows the end of counts more than what the others did. If each one ended, the operation
// worked only if all of them did, and one that failed counts more than one that someone
// cancelled. While it runs, the reason is only why the parts that run do not go on.
func combined(parts []Operation) app.Outcome {
	has := func(result app.Result) bool {
		return slices.ContainsFunc(parts, func(part Operation) bool { return part.Result == result })
	}
	reasonOf := func(counts func(app.Result) bool) string {
		var reasons []string
		for i := range parts {
			if parts[i].Reason != "" && counts(parts[i].Result) {
				reasons = append(reasons, placeOf(parts[i])+", "+parts[i].Reason)
			}
		}
		return together(reasons)
	}
	all := reasonOf(func(app.Result) bool { return true })
	switch {
	case has(app.Unknown):
		return app.Outcome{Result: app.Unknown, Reason: all, Applied: true}
	case has(app.Running):
		return app.Outcome{Result: app.Running, Reason: reasonOf(func(r app.Result) bool { return r == app.Running }), Applied: true}
	case has(app.Abandoned):
		return app.Outcome{Result: app.Abandoned, Reason: all, Applied: true}
	case has(app.Failed), has(app.Undone):
		return app.Outcome{Result: app.Failed, Reason: all}
	case has(app.Cancelled):
		return app.Outcome{Result: app.Cancelled, Reason: all}
	default:
		return app.Outcome{Result: app.Succeeded, Applied: true}
	}
}
