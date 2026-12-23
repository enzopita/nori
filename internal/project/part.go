package project

import (
	"context"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// An operation that covers several machines has parts, which are operations too, and so
// has an import, which importing.go is about. Each one goes on, ends and is abandoned as
// any other does. The operation that they belong to is never sent to a machine. It ends
// together with the last part.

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
		operation.Result = combined(operation.Parts).Result
		return operation
	}
	if _, err := m.agents.Of(operation.App.Machine.Fingerprint); err != nil && (operation.Allowed || isOfImport(operation)) {
		operation.Result = app.Unknown
	}
	return operation
}

// combined is how an operation goes or ended, from how its parts did. One part that nobody
// knows the end of counts more than what the others did. If each one ended, the operation
// worked only if all of them did.
func combined(parts []Operation) app.Outcome {
	var reasons []string
	for i := range parts {
		if parts[i].Reason != "" {
			reasons = append(reasons, "on "+parts[i].App.Machine.Name+", "+parts[i].Reason)
		}
	}
	reason := strings.Join(reasons, "; ")
	for _, result := range []app.Result{app.Unknown, app.Running, app.Abandoned} {
		if slices.ContainsFunc(parts, func(part Operation) bool { return part.Result == result }) {
			return app.Outcome{Result: result, Reason: reason, Applied: true}
		}
	}
	if slices.ContainsFunc(parts, func(part Operation) bool { return part.Result != app.Succeeded }) {
		return app.Outcome{Result: app.Failed, Reason: reason}
	}
	return app.Outcome{Result: app.Succeeded, Applied: true}
}
