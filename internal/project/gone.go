package project

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// EndedOperation is an operation that ended, with what became of what it is about.
type EndedOperation struct {
	Operation
	// exists has the ID of each app, and of the project, the volume and the secret of the
	// operation, that the server still has.
	exists map[string]bool
}

// IsGone reports whether the app, the volume, the secret or the project with an ID does not
// exist anymore. Another one can have its name. It is false while the operation runs.
func (o EndedOperation) IsGone(id string) bool { return !o.EndedAt.IsZero() && !o.exists[id] }

// Subject is the ID of what an operation is about.
func Subject(o Operation) string {
	switch {
	case o.App.ID != "":
		return o.App.ID
	case o.Deletes.ID != "":
		return o.Deletes.ID
	case o.Replaces.ID != "":
		return o.Replaces.ID
	default:
		return o.App.Project.ID
	}
}

// AsNow finds out what became of what an operation is about, if the operation ended. The
// reasons that the machines gave then lose the commands about an app that is gone.
func (m *Manager) AsNow(ctx context.Context, by access.Identity, o Operation) (EndedOperation, error) {
	found := EndedOperation{Operation: o, exists: map[string]bool{}}
	if o.EndedAt.IsZero() {
		return found, nil
	}
	view, of := m.control.View(by), o.App.Project
	withName, err := view.Project(ctx, of.Name)
	if err != nil && !errors.Is(err, store.ErrProjectNotFound) {
		return EndedOperation{}, err
	}
	found.exists[withName.ID] = err == nil
	apps, err := view.AppsOfProject(ctx, of.ID)
	if err != nil {
		return EndedOperation{}, err
	}
	named := map[string]bool{"": found.exists[of.ID]} // for a command about the project
	for i := range apps {
		found.exists[apps[i].ID], named[apps[i].Name] = true, true
	}
	if o.Deletes.ID != "" {
		volume, err := view.Volume(ctx, of.ID, o.Deletes.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return EndedOperation{}, err
		}
		found.exists[volume.ID] = err == nil
	}
	if o.Replaces.ID != "" {
		secret, err := view.Secret(ctx, of.ID, o.Replaces.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return EndedOperation{}, err
		}
		found.exists[secret.ID] = err == nil
	}
	dropAdvice(&found.Operation, named)
	return found, nil
}

// advice is a sentence of a reason in which a machine says what a person can do with a
// command of nori, as in: To start it: nori app start blog/db. It has the name of the app, if
// the command is about one, and otherwise the command is about the project. A period in it,
// as in the name of a registry, has no space after it. A sentence that begins with This says
// what the command does.
var advice = regexp.MustCompile("\\. To [^.]*\\bnori [a-z]+ [a-z]+ `?[a-z0-9-]+(?:/([a-z0-9-]+))?(?:[^.]|\\.[^ ])*(?:\\. This (?:[^.]|\\.[^ ])*)?")

// dropAdvice drops from the reasons of an operation the advice about each app that is not
// among the ones with these names. The reason of a whole one has the ones of its parts.
func dropAdvice(o *Operation, named map[string]bool) {
	without := func(reason string) string {
		return advice.ReplaceAllStringFunc(reason, func(sentence string) string {
			if named[advice.FindStringSubmatch(sentence)[1]] {
				return sentence
			}
			return ""
		})
	}
	if len(o.Parts) == 0 {
		o.Reason = without(o.Reason)
	}
	for i := range o.Parts {
		part := &o.Parts[i]
		reason := without(part.Reason)
		if reason == part.Reason {
			continue
		}
		// The reason of the whole operation joins them without their last period.
		o.Reason = strings.Replace(o.Reason, strings.TrimSuffix(part.Reason, "."), strings.TrimSuffix(reason, "."), 1)
		part.Reason = reason
	}
}
