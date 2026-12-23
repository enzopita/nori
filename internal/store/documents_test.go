package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // to see what the store wrote

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// largeDocument returns the document of an app that has almost the largest size.
func largeDocument() app.Document {
	return app.Document{
		Image: "nginx:1.29", Ports: []app.Port{{Container: 80, Machine: 8080}},
		Files: []app.File{{Path: "/etc/large", Content: strings.Repeat("large ", app.MaxDocument/6-100)}},
	}
}

// change makes a change to the project blog.
func (d data) change(t *testing.T, do func(*store.ProjectChange) error) error {
	t.Helper()
	return d.ChangeProject(t.Context(), d.by, "blog", store.AuditEntry{Action: "change", Result: "success"}, do)
}

// startApp starts the operation that creates an app of the project blog.
func (d data) startApp(t *testing.T, name string, document app.Document) (started store.Operation, err error) {
	t.Helper()
	err = d.change(t, func(change *store.ProjectChange) error {
		started, err = change.CreateApp(t.Context(), name, d.machine, document, nil)
		return err
	})
	return started, err
}

// createApp is startApp for an app that the test needs.
func (d data) createApp(t *testing.T, name string, document app.Document) store.Operation {
	t.Helper()
	started, err := d.startApp(t, name, document)
	if err != nil {
		t.Fatal(err)
	}
	return started
}

func newProject(t *testing.T) data {
	t.Helper()
	d := newData(t)
	if err := d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "create-project", Result: "success"}, func(change *store.InstallationChange) error {
		_, err := change.CreateProject(t.Context(), "blog")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

// run runs a statement on the file of the store.
func (d data) run(t *testing.T, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dir, "nori.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

// writtenBy returns how many bytes do makes SQLite write, before it moves them to the
// first file.
func (d data) writtenBy(t *testing.T, do func()) int64 {
	t.Helper()
	d.run(t, `PRAGMA wal_checkpoint(TRUNCATE)`)
	do()
	written, err := os.Stat(filepath.Join(d.dir, "nori.db-wal"))
	if err != nil {
		t.Fatal(err)
	}
	return written.Size()
}

// steps are what the server records of an operation as it goes on, in order.
var steps = []struct {
	name   string
	record func(*testing.T, *store.OperationChange) error
}{
	{"that the machine can begin", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.Allow(t.Context())
	}},
	{"a step", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.Begin(t.Context(), []app.Step{app.Downloading})
	}},
	{"why it waits", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.Explain(t.Context(), "the machine waits")
	}},
	{"that someone cancelled it", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.Cancel(t.Context())
	}},
	{"the revision that it made", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.AddRevision(t.Context(), "docker.io/library/nginx@sha256:1", true, true)
	}},
	{"the ports that it keeps", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.KeepPorts(t.Context())
	}},
	{"how it ended", func(t *testing.T, change *store.OperationChange) error {
		t.Helper()
		return change.End(t.Context(), app.Succeeded, "")
	}},
}

// progress records each step of an operation.
func progress(t *testing.T, d data, operation store.Operation) error {
	t.Helper()
	for _, step := range steps {
		if err := d.ChangeOperation(t.Context(), operation.ID, func(change *store.OperationChange) error { return step.record(t, change) }); err != nil {
			return err
		}
	}
	return nil
}

func TestProgressOfAnOperationWritesOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	created := d.createApp(t, "web", largeDocument())
	for _, step := range steps {
		written := d.writtenBy(t, func() {
			if err := d.ChangeOperation(t.Context(), created.ID, func(change *store.OperationChange) error { return step.record(t, change) }); err != nil {
				t.Errorf("to record %s returned %v", step.name, err)
			}
		})
		if written > 100<<10 {
			t.Errorf("to record %s, SQLite wrote %d KiB", step.name, written>>10)
		}
	}
}

// damageDocuments makes each read of a whole document fail.
const damageDocuments = `UPDATE documents SET content = 'damaged'`

func TestWriteDoesNotReadADocumentThatItDoesNotNeed(t *testing.T) {
	t.Parallel()
	inProject := func(do func(*testing.T, *store.ProjectChange, store.Operation) error) func(*testing.T, data, store.Operation) error {
		return func(t *testing.T, d data, created store.Operation) error {
			t.Helper()
			return d.change(t, func(change *store.ProjectChange) error { return do(t, change, created) })
		}
	}
	inInstallation := func(do func(*testing.T, *store.InstallationChange, store.Project) error) func(*testing.T, data, store.Operation) error {
		return func(t *testing.T, d data, _ store.Operation) error {
			t.Helper()
			return d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "change", Result: "success"}, func(change *store.InstallationChange) error {
				project, err := change.Project(t.Context(), "blog")
				if err != nil {
					return err
				}
				return do(t, change, project)
			})
		}
	}
	for name, write := range map[string]func(*testing.T, data, store.Operation) error{
		"the progress of an operation": progress,
		"the number of an agent": func(t *testing.T, d data, _ store.Operation) error {
			t.Helper()
			_, err := d.OfferNumber(t.Context(), d.machine, 0, 1, nil)
			return err
		},
		"finding an app": inProject(func(t *testing.T, change *store.ProjectChange, _ store.Operation) error {
			t.Helper()
			_, err := change.App(t.Context(), "web")
			return err
		}),
		"finding the operation of an app": inProject(func(t *testing.T, change *store.ProjectChange, created store.Operation) error {
			t.Helper()
			_, err := change.UnfinishedOperation(t.Context(), created.App.ID)
			return err
		}),
		"finding what depends on an app": inProject(func(t *testing.T, change *store.ProjectChange, _ store.Operation) error {
			t.Helper()
			_, err := change.Dependents(t.Context())
			return err
		}),
		"an operation that gives no document": func(t *testing.T, d data, created store.Operation) error {
			t.Helper()
			if err := progress(t, d, created); err != nil {
				return err
			}
			return d.change(t, func(change *store.ProjectChange) error {
				_, err := change.StartOperation(t.Context(), created.App.ID, app.Stop, nil)
				return err
			})
		},
		"a request that was made already": func(t *testing.T, d data, created store.Operation) error {
			t.Helper()
			if err := progress(t, d, created); err != nil {
				return err
			}
			request := store.KeyedRequest{Key: "key", Content: []byte("stop")}
			if err := d.change(t, func(change *store.ProjectChange) error {
				if _, err := change.StartOperation(t.Context(), created.App.ID, app.Change, &app.Document{Image: "nginx:1.30"}); err != nil {
					return err
				}
				return change.UseKey(t.Context(), request, nil)
			}); err != nil {
				return err
			}
			d.run(t, damageDocuments)
			return d.change(t, func(change *store.ProjectChange) error {
				used, err := change.UsedKey(t.Context(), request)
				if used.Document != nil {
					t.Error("the change read the document")
				}
				return err
			})
		},
		"what a project has": inInstallation(func(t *testing.T, change *store.InstallationChange, project store.Project) error {
			t.Helper()
			_, err := change.Contents(t.Context(), project)
			return err
		}),
		"the operation of a project": inInstallation(func(t *testing.T, change *store.InstallationChange, project store.Project) error {
			t.Helper()
			_, err := change.UnfinishedOperation(t.Context(), project)
			return err
		}),
		"forgetting a machine": inInstallation(func(t *testing.T, change *store.InstallationChange, _ store.Project) error {
			t.Helper()
			found, err := change.MachineContents(t.Context(), "primary")
			if err != nil {
				return err
			}
			return change.ForgetMachine(t.Context(), found, func(change *store.OperationChange) error {
				return change.End(t.Context(), app.Abandoned, "")
			})
		}),
		"replacing a secret": func(t *testing.T, d data, created store.Operation) error {
			t.Helper()
			if err := d.change(t, func(change *store.ProjectChange) error {
				if _, err := change.CreateSecret(t.Context(), "PASSWORD", "first"); err != nil {
					return err
				}
				_, err := change.UseSecrets(t.Context(), created.ID, []string{"PASSWORD"})
				return err
			}); err != nil {
				return err
			}
			if err := progress(t, d, created); err != nil {
				return err
			}
			return d.change(t, func(change *store.ProjectChange) error {
				secret, err := change.Secret(t.Context(), "PASSWORD")
				if err != nil {
					return err
				}
				using, err := change.AppsUsing(t.Context(), secret.ID)
				if err != nil {
					return err
				}
				replacement, err := change.ReplaceSecret(t.Context(), secret, "second", store.Receivers{Parts: using})
				if len(replacement.Parts) != 1 {
					t.Errorf("it has the parts %v, want one", replacement.Parts)
				}
				return err
			})
		},
		"canceling an import": func(t *testing.T, d data, _ store.Operation) error {
			t.Helper()
			var started store.Operation
			if err := d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "import", Result: "success"}, func(change *store.InstallationChange) error {
				project, err := change.CreateProject(t.Context(), "imported")
				if err != nil {
					return err
				}
				started, err = change.StartImport(t.Context(), project, d.machine, []string{"docker.io/library/nginx:1.29"}, func(change *store.ProjectChange) error {
					_, err := change.CreateApp(t.Context(), "web", d.machine, app.Document{Image: "nginx:1.29"}, nil)
					return err
				})
				return err
			}); err != nil {
				return err
			}
			d.run(t, damageDocuments)
			return d.ChangeOperation(t.Context(), started.ID, func(change *store.OperationChange) error {
				if err := change.UndoImport(t.Context()); err != nil {
					return err
				}
				return change.End(t.Context(), app.Cancelled, "")
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newProject(t)
			created := d.createApp(t, "web", app.Document{Image: "nginx:1.29", Dependencies: []app.Dependency{{App: "db", Until: app.UntilStarted}}})
			d.run(t, damageDocuments)
			if err := write(t, d, created); err != nil {
				t.Errorf("it returned %v", err)
			}
		})
	}
}
