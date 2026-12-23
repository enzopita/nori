package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/enzopita/nori/internal/store"
)

// data is an open store with a user and a machine.
type data struct {
	*store.Store
	dir     string
	by      int64             // ID of the first access token
	machine [sha256.Size]byte // fingerprint of the machine primary
}

func newData(t *testing.T) data {
	t.Helper()
	d := data{dir: t.TempDir(), machine: sha256.Sum256([]byte("primary"))}
	var err error
	if d.Store, err = store.Open(t.Context(), d.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	hash := sha256.Sum256([]byte("first"))
	first := store.AccessToken{Name: "first", User: "admin", Permission: "admin", Scope: store.Scope{Installation: true}}
	if _, err := d.CreateFirstUser(t.Context(), first, hash[:], store.AuditEntry{Action: "setup", Result: "success"}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	found, err := d.FindAccessToken(t.Context(), hash[:])
	if err != nil {
		t.Fatal(err)
	}
	d.by = found.ID
	joinToken := sha256.Sum256([]byte("join"))
	if err := d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "join-token", Result: "success"}, func(change *store.InstallationChange) error {
		return change.CreateJoinToken(t.Context(), joinToken[:], time.Now().Add(100*365*24*time.Hour)) // SQLite has the real time, also in a bubble
	}); err != nil {
		t.Fatal(err)
	}
	machine := store.Machine{Name: "primary", Architecture: "amd64", PodmanVersion: "5.4.2", Fingerprint: d.machine}
	if err := d.AddMachine(t.Context(), joinToken[:], machine, store.AuditEntry{Action: "join", Result: "success"}); err != nil {
		t.Fatal(err)
	}
	return d
}

// hold opens a change that stays open until release is called, which returns what the
// change returned. The change fails with the error that release receives.
func (d data) hold(t *testing.T) (release func(error) error) {
	t.Helper()
	isOpen, end, ended := make(chan struct{}), make(chan error), make(chan error, 1)
	go func() {
		ended <- d.ChangeInstallation(t.Context(), d.by, store.AuditEntry{Action: "hold", Result: "success"}, func(change *store.InstallationChange) error {
			if _, err := change.CreateProject(t.Context(), "held"); err != nil {
				return err
			}
			close(isOpen)
			return <-end
		})
	}()
	<-isOpen
	return func(err error) error {
		end <- err
		return <-ended
	}
}

// writes are the ways to write in the store: in a change, and with nothing else.
var writes = map[string]func(context.Context, data) error{
	"a change": func(ctx context.Context, d data) error {
		return d.ChangeInstallation(ctx, d.by, store.AuditEntry{Action: "write", Result: "success"}, func(change *store.InstallationChange) error {
			return change.CreateJoinToken(ctx, []byte("another"), time.Now())
		})
	},
	"an entry of the audit log": func(ctx context.Context, d data) error {
		return d.AddAuditEntry(ctx, store.AuditEntry{Action: "write", Result: "success"})
	},
	"what a machine has": func(ctx context.Context, d data) error { return d.UpdateMachine(ctx, d.machine, "arm64", "6.0.0") },
	"when a machine was seen": func(ctx context.Context, d data) error {
		return d.SawMachine(ctx, d.machine, time.Now().Add(100*365*24*time.Hour))
	},
	"the number of an agent": func(ctx context.Context, d data) error { return d.KeptNumber(ctx, d.machine, 7) },
	"a refused agent": func(ctx context.Context, d data) error {
		return d.RefuseAgent(ctx, d.machine, store.Refusal{ID: "refusal", Reason: "number"})
	},
	"the keys of the server": func(ctx context.Context, d data) error {
		pair := store.KeyPair{Certificate: []byte("certificate"), Key: []byte("key")}
		return d.SaveAuthority(ctx, store.Authority{MLDSA: pair, ECDSA: pair})
	},
}

func TestWriteLeavesAtOnceIfItIsCanceledWhileAnotherOneIsOpen(t *testing.T) {
	t.Parallel()
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := newData(t)
				release := d.hold(t)
				ctx, cancel := context.WithCancel(t.Context())
				written := make(chan error, 1)
				go func() { written <- write(ctx, d) }()
				time.Sleep(time.Second) // until it waits for the other one

				cancel()
				canceledAt := time.Now()
				if err := <-written; !errors.Is(err, context.Canceled) {
					t.Errorf("it returned %v, want %v", err, context.Canceled)
				}
				if waited := time.Since(canceledAt); waited != 0 {
					t.Errorf("it waited %v after it was canceled", waited)
				}
				if err := release(nil); err != nil {
					t.Errorf("the change that was open returned %v", err)
				}
			})
		})
	}
}

func TestWriteWaitsForTheOneThatIsOpenHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := newData(t)
				release := d.hold(t)
				written := make(chan error, 1)
				go func() { written <- write(t.Context(), d) }()
				time.Sleep(time.Minute) // longer than SQLite waits

				if err := release(nil); err != nil {
					t.Errorf("the change that was open returned %v", err)
				}
				if err := <-written; err != nil {
					t.Errorf("the write returned %v", err)
				}
			})
		})
	}
}

func TestWriteInsideAChangeFailsInsteadOfWaitingForIt(t *testing.T) {
	t.Parallel()
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := newData(t)
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				startedAt := time.Now()
				err := d.ChangeInstallation(ctx, d.by, store.AuditEntry{Action: "outside", Result: "success"}, func(*store.InstallationChange) error {
					return write(ctx, d)
				})
				if err == nil {
					t.Error("it returned no error")
				}
				if waited := time.Since(startedAt); waited != 0 {
					t.Errorf("it waited %v", waited)
				}
			})
		})
	}
}

func TestWritesGoOnAfterAChangeThatFails(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(cancel func()) error{
		"with an error":             func(func()) error { return errors.New("failed") },
		"because its context ended": func(cancel func()) error { cancel(); return nil },
		"with a panic":              func(func()) error { panic("failed") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := newData(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				func() {
					defer func() { recover() }() //nolint:errcheck // net/http does the same to a handler
					if err := d.ChangeInstallation(ctx, d.by, store.AuditEntry{Action: "fail", Result: "success"}, func(change *store.InstallationChange) error {
						if _, err := change.CreateProject(ctx, "blog"); err != nil {
							return err
						}
						return fail(cancel)
					}); err == nil {
						t.Error("the change returned no error")
					}
				}()

				after, stop := context.WithTimeout(t.Context(), time.Minute)
				defer stop()
				if err := d.AddAuditEntry(after, store.AuditEntry{Action: "after", Result: "success"}); err != nil {
					t.Errorf("the write after it returned %v", err)
				}
				projects, err := d.View(d.by).Projects(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(projects) > 0 {
					t.Errorf("the change left %v", projects)
				}
				if got, want := d.actions(t), []string{"setup", "join-token", "join", "after"}; !slices.Equal(got, want) {
					t.Errorf("the audit log has %v, want %v", got, want)
				}
			})
		})
	}
}

func TestWritesHappenInTheOrderInWhichTheyCame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newData(t)
		release := d.hold(t)
		want := []string{"setup", "join-token", "join", "hold"}
		var waiting sync.WaitGroup
		for i := range 20 {
			action := strconv.Itoa(i)
			want = append(want, action)
			waiting.Go(func() {
				if err := d.AddAuditEntry(t.Context(), store.AuditEntry{Action: action, Result: "success"}); err != nil {
					t.Errorf("the write %s returned %v", action, err)
				}
			})
			synctest.Wait() // until it waits too
		}

		if err := release(nil); err != nil {
			t.Errorf("the change returned %v", err)
		}
		waiting.Wait()
		if got := d.actions(t); !slices.Equal(got, want) {
			t.Errorf("the audit log has %v, want %v", got, want)
		}
	})
}

// actions returns the action of each entry of the audit log.
func (d data) actions(t *testing.T) []string {
	t.Helper()
	page, err := d.AuditLog(t.Context(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	actions := make([]string, len(page.Entries))
	for i := range page.Entries {
		actions[i] = page.Entries[i].Action
	}
	return actions
}

func TestReadsGoOnWhileAChangeIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newData(t)
		release := d.hold(t)
		startedAt := time.Now()
		projects, err := d.View(d.by).Projects(t.Context())
		if err != nil {
			t.Errorf("a read returned %v", err)
		}
		if waited := time.Since(startedAt); waited != 0 {
			t.Errorf("the read waited %v", waited)
		}
		if len(projects) > 0 {
			t.Errorf("the read found %v, which the change did not finish yet", projects)
		}
		if err := release(nil); err != nil {
			t.Errorf("the change returned %v", err)
		}
	})
}
