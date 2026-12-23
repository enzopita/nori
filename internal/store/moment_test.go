package store_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// readWhile makes changes one after the other, and calls read again and again meanwhile. It
// stops once the test fails.
func readWhile(t *testing.T, changes int, change func(int) error, read func()) {
	t.Helper()
	var ended atomic.Bool
	var changing sync.WaitGroup
	defer changing.Wait()
	changing.Go(func() {
		defer ended.Store(true)
		for i := range changes {
			if t.Failed() {
				return
			}
			if err := change(i); err != nil {
				t.Errorf("the change %d returned %v", i, err)
			}
		}
	})
	for !ended.Load() && !t.Failed() {
		read()
	}
}

// startRemoval starts the operation that removes the project blog, with a part for the
// machine primary.
func (d data) startRemoval(t *testing.T) (started store.Operation, err error) {
	t.Helper()
	err = d.changeInstallation(t, func(change *store.InstallationChange) error {
		project, err := change.Project(t.Context(), "blog")
		if err != nil {
			return err
		}
		started, err = change.RemoveProject(t.Context(), project, []store.Machine{{Fingerprint: d.machine}}, true)
		return err
	})
	return started, err
}

// Whoever reads an operation that runs takes its result from its parts.
func TestOperationIsReadTogetherWithItsParts(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	const reason = "Podman does not answer"
	first, err := d.startRemoval(t)
	if err != nil {
		t.Fatal(err)
	}
	var current atomic.Pointer[store.Operation]
	current.Store(&first)

	readWhile(t, 100, func(int) error {
		removal := current.Load()
		if err := d.ChangeOperation(t.Context(), removal.Parts[0].ID, func(part *store.OperationChange) error {
			if err := part.End(t.Context(), app.Failed, reason); err != nil {
				return err
			}
			whole, err := part.Whole(t.Context())
			if err != nil {
				return err
			}
			return whole.End(t.Context(), app.Failed, "on primary, "+reason)
		}); err != nil {
			return err
		}
		next, err := d.startRemoval(t)
		if err != nil {
			return err
		}
		current.Store(&next)
		return nil
	}, func() {
		found, err := d.View(d.by).Operation(t.Context(), current.Load().ID)
		if err != nil {
			t.Fatal(err)
		}
		if found.Parts[0].EndedAt.IsZero() {
			return
		}
		if found.EndedAt.IsZero() {
			t.Errorf("the only part ended as %s, and the operation did not end", found.Parts[0].Result)
		}
		if found.Reason == "" {
			t.Errorf("the only part ended as %s, and the operation does not say why", found.Parts[0].Result)
		}
	})
}
