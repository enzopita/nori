package store_test

import (
	"errors"
	"fmt"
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
			if err := part.End(t.Context(), app.Outcome{Result: app.Failed, Reason: reason}); err != nil {
				return err
			}
			whole, err := part.Whole(t.Context())
			if err != nil {
				return err
			}
			return whole.End(t.Context(), app.Outcome{Result: app.Failed, Reason: "on primary, " + reason})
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

// createAppWithVolume starts an operation that creates an app together with a volume of
// its own.
func (d data) createAppWithVolume(t *testing.T, i int) error {
	t.Helper()
	document := app.Document{Image: "nginx:1.29", Volumes: []app.UsedVolume{{Name: fmt.Sprintf("data-%d", i), Folder: "/data"}}}
	_, err := d.startApp(t, fmt.Sprintf("web-%d", i), document)
	return err
}

func TestContentsOfAProjectAreOfOneMoment(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	project, err := d.View(d.by).Project(t.Context(), "blog")
	if err != nil {
		t.Fatal(err)
	}
	readWhile(t, 100, func(i int) error { return d.createAppWithVolume(t, i) }, func() {
		found, err := d.View(d.by).Contents(t.Context(), project)
		if err != nil {
			t.Fatal(err)
		}
		if len(found.Apps) != len(found.Volumes) {
			t.Errorf("the project has %d apps and %d volumes, and each app was created with a volume", len(found.Apps), len(found.Volumes))
		}
	})
}

func TestContentsOfAMachineAreOfOneMoment(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	readWhile(t, 100, func(i int) error { return d.createAppWithVolume(t, i) }, func() {
		found, err := d.View(d.by).MachineContents(t.Context(), "primary")
		if err != nil {
			t.Fatal(err)
		}
		if len(found.Apps) != len(found.Volumes) {
			t.Errorf("the machine has %d apps and %d volumes, and each app was created with a volume", len(found.Apps), len(found.Volumes))
		}
		if len(found.Apps) != len(found.Unfinished) {
			t.Errorf("the machine has %d apps and %d operations, and each app is being created", len(found.Apps), len(found.Unfinished))
		}
	})
}

func TestRevisionIsOfOneMoment(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	if err := d.change(t, func(change *store.ProjectChange) error {
		_, err := change.CreateSecret(t.Context(), "PASSWORD", "hunter2")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	document := app.Document{Image: "nginx:1.29", Volumes: []app.UsedVolume{{Name: "data", Folder: "/data"}}}
	var created store.Operation
	if err := d.change(t, func(change *store.ProjectChange) (err error) {
		if created, err = change.CreateApp(t.Context(), "web", d.machine, document, nil); err != nil {
			return err
		}
		_, err = change.UseSecrets(t.Context(), created.ID, []string{"PASSWORD"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := progress(t, d, created); err != nil {
		t.Fatal(err)
	}

	readWhile(t, 200, func(i int) error {
		removedAt := []string{"1", "NULL"}[i%2]
		d.run(t, `BEGIN IMMEDIATE; UPDATE volumes SET removed_at = `+removedAt+`; UPDATE secrets SET removed_at = `+removedAt+`; COMMIT`)
		return nil
	}, func() {
		found, err := d.View(d.by).Revision(t.Context(), created.App.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if found.Volumes[0].Deleted != found.Secrets[0].Deleted {
			t.Errorf("deleted is %t for the volume and %t for the secret, and both always change together", found.Volumes[0].Deleted, found.Secrets[0].Deleted)
		}
	})
}

func TestViewOfOneMomentStaysAsItWasWhileOthersWrite(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	if err := d.change(t, func(change *store.ProjectChange) error {
		_, err := change.CreateSecret(t.Context(), "PASSWORD", "hunter2")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	found, err := d.View(d.by).InProject(t.Context(), "blog", func(view store.View, project store.Project) ([]store.Secret, error) {
		if err := d.changeInstallation(t, func(change *store.InstallationChange) error {
			_, err := change.RemoveProject(t.Context(), project, nil, true)
			return err
		}); err != nil {
			t.Errorf("the project could not be removed while the view was open: %v", err)
		}
		return view.Secrets(t.Context(), project.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 {
		t.Errorf("the view has the secrets %v, want the one that the project had when it opened", found)
	}
	if _, err := d.View(d.by).Project(t.Context(), "blog"); !errors.Is(err, store.ErrProjectNotFound) {
		t.Errorf("another view returned %v, want %v", err, store.ErrProjectNotFound)
	}
}
