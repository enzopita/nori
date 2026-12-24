package store_test

import (
	"errors"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// Whoever changes an operation takes ErrNotFound for one that ended, and goes on without it.
func TestChangeThatFailsIsNotTakenForAnOperationThatEnded(t *testing.T) {
	t.Parallel()
	fails := func(*store.OperationChange) error { return store.ErrNotFound } // for something else
	for name, change := range map[string]func(*testing.T, data, store.Operation) error{
		"when the server records how it goes": func(t *testing.T, d data, o store.Operation) error {
			t.Helper()
			return d.ChangeOperation(t.Context(), o.ID, fails)
		},
		"when someone asks for it": func(t *testing.T, d data, o store.Operation) error {
			t.Helper()
			return d.change(t, func(change *store.ProjectChange) error {
				_, err := change.ChangeOperation(t.Context(), o.ID, fails)
				return err
			})
		},
		"when its machine is forgotten": func(t *testing.T, d data, _ store.Operation) error {
			t.Helper()
			return d.changeInstallation(t, func(change *store.InstallationChange) error {
				found, err := change.MachineContents(t.Context(), "primary")
				if err != nil {
					return err
				}
				return change.ForgetMachine(t.Context(), found, fails)
			})
		},
		"when the agent of its machine is accepted without it": func(t *testing.T, d data, o store.Operation) error {
			t.Helper()
			refusal := store.Refusal{ID: "refusal", Reason: "missing-operation", Number: 7, Without: []string{o.ID}}
			if err := d.RefuseAgent(t.Context(), d.machine, refusal); err != nil {
				return err
			}
			return d.changeInstallation(t, func(change *store.InstallationChange) error {
				_, err := change.AcceptAgent(t.Context(), "primary", refusal.ID, fails)
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newProject(t)
			created := d.createApp(t, "web", app.Document{Image: "nginx:1.29"})
			err := change(t, d, created)
			if err == nil {
				t.Error("it returned no error, so the operation never ends")
			}
			if errors.Is(err, store.ErrNotFound) {
				t.Errorf("it returned %q, which means that the operation ended", err)
			}
		})
	}
}

func TestOperationOfAnotherProjectIsNotFound(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	created := d.createApp(t, "api", app.Document{Image: "nginx:1.29"})
	if err := d.changeInstallation(t, func(change *store.InstallationChange) error {
		_, err := change.CreateProject(t.Context(), "shop")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := d.ChangeProject(t.Context(), d.by, "shop", store.AuditEntry{Action: "change", Result: "success"}, func(change *store.ProjectChange) error {
		_, err := change.ChangeOperation(t.Context(), created.ID, func(*store.OperationChange) error { return nil })
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("it returned %v, want %v", err, store.ErrNotFound)
	}
}

// changeInstallation makes a change to what belongs to no project.
func (d data) changeInstallation(t *testing.T, do func(*store.InstallationChange) error) error {
	t.Helper()
	return d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "change", Result: "success"}, do)
}
