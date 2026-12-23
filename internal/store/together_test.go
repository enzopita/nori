package store_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// callers is how many callers the tests have that never wait for each other. With the race
// detector, SQLite takes tens of milliseconds for each thing that one of them does.
const callers = 40

// together calls do for each caller at the same time, and returns what each one got.
func together(do func(caller int) error) []error {
	results := make([]error, callers)
	start := make(chan struct{})
	var calling sync.WaitGroup
	for caller := range callers {
		calling.Go(func() {
			<-start
			results[caller] = do(caller)
		})
	}
	close(start)
	calling.Wait()
	return results
}

// entries returns how many entries of the audit log have an action, by their result.
func (d data) entries(t *testing.T, action string) map[string]int {
	t.Helper()
	page, err := d.AuditLog(t.Context(), 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for i := range page.Entries {
		if page.Entries[i].Action == action {
			found[page.Entries[i].Result]++
		}
	}
	return found
}

func TestOneOfTheChangesFromTheSameRevisionWins(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	created := d.createApp(t, "web", app.Document{Image: "nginx:1.29"})
	if err := progress(t, d, created); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var won []string // the ID of each operation that started
	results := together(func(caller int) error {
		entry := store.AuditEntry{Action: "contested", Target: "blog/web", Result: "success"}
		return d.ChangeProject(t.Context(), d.by, "blog", entry, func(change *store.ProjectChange) error {
			found, err := change.App(t.Context(), "web")
			if err != nil {
				return err
			}
			if found.Revision.Number != 1 {
				return fmt.Errorf("the app has the revision %d", found.Revision.Number)
			}
			started, err := change.StartOperation(t.Context(), found.ID, app.Change, &app.Document{Image: fmt.Sprintf("nginx:1.%d", caller)})
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			won = append(won, started.ID)
			return nil
		})
	})
	if len(won) != 1 {
		t.Fatalf("%d changes started an operation, want one", len(won))
	}
	for caller, err := range results {
		if err == nil {
			continue
		}
		if want := (store.BusyError{Operation: won[0]}); !errors.Is(err, want) {
			t.Errorf("the caller %d got %v, want %v", caller, err, want)
		}
	}
	if got := d.entries(t, "contested"); len(got) != 1 || got["accepted"] != 1 {
		t.Errorf("the audit log has these results of the changes: %v, want one that was accepted", got)
	}
}

func TestRequestThatManyMakeAtTheSameTimeChangesSomethingOnce(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	errMade := errors.New("made already")
	const requests = 5
	results := together(func(caller int) error {
		request := store.KeyedRequest{Key: fmt.Sprintf("key-%d", caller%requests), Content: []byte("create an app")}
		name := fmt.Sprintf("web-%d", caller%requests)
		return d.ChangeProject(t.Context(), d.by, "blog", store.AuditEntry{Action: "keyed", Target: name, Result: "success"}, func(change *store.ProjectChange) error {
			used, err := change.UsedKey(t.Context(), request)
			if err == nil {
				if used.Target != name {
					t.Errorf("the key of %s says that it is of %s", name, used.Target)
				}
				return errMade
			}
			if !errors.Is(err, store.ErrKeyNotUsed) {
				return err
			}
			if _, err := change.CreateApp(t.Context(), name, d.machine, app.Document{Image: "nginx:1.29"}, nil); err != nil {
				return err
			}
			return change.UseKey(t.Context(), request, []byte("{}"))
		})
	})
	changed := 0
	for caller, err := range results {
		switch {
		case err == nil:
			changed++
		case !errors.Is(err, errMade):
			t.Errorf("the caller %d got %v", caller, err)
		}
	}
	if changed != requests {
		t.Errorf("%d requests changed something, want %d", changed, requests)
	}
	if got := d.entries(t, "keyed"); len(got) != 1 || got["accepted"] != requests {
		t.Errorf("the audit log has these results of the requests: %v, want %d that were accepted", got, requests)
	}
}

func TestManyCallersCreateAppsWhileOthersReadAndMachinesAreSeen(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	document := app.Document{Image: "nginx:1.29", Files: []app.File{{Path: "/etc/site", Content: strings.Repeat("large ", 1<<10)}}}
	results := together(func(caller int) error {
		switch caller % 4 {
		case 0:
			return errors.Join(d.UpdateMachine(t.Context(), d.machine, "arm64", "6.0.0"), d.SawMachine(t.Context(), d.machine, time.Now()))
		case 1:
			_, err := d.View(d.by).Apps(t.Context())
			return err
		default:
			created, err := d.startApp(t, fmt.Sprintf("web-%d", caller), document)
			if err != nil {
				return err
			}
			return progress(t, d, created)
		}
	})
	for caller, err := range results {
		if err != nil {
			t.Errorf("the caller %d got %v", caller, err)
		}
	}
	found, err := d.View(d.by).Apps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := callers / 2; len(found) != want {
		t.Errorf("there are %d apps, want %d", len(found), want)
	}
	if damaged := slices.IndexFunc(found, func(a store.App) bool { return !a.Document.Is(document) || a.Revision == nil }); damaged >= 0 {
		t.Errorf("the app %s does not have its document, or no revision", found[damaged].Name)
	}
	if got := d.entries(t, "change"); got["accepted"] != callers/2 || got[string(app.Succeeded)] != callers/2 {
		t.Errorf("the audit log has these results of the creations: %v, want %d that were accepted and as many that succeeded", got, callers/2)
	}
}
