package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// ErrSecretUsesChanged means that a secret is not used by the apps that whoever asked for
// its replacement saw, or that it does not have the value from then.
var ErrSecretUsesChanged = errors.New("other apps use the secret now, or someone replaced it, and nothing changed")

// SecretUses are the apps that use a secret at this moment, which get its new value when
// someone replaces it.
type SecretUses struct {
	Project string // its name
	Secret
	Users []SecretUser // by name
}

// SecretUser is an app that uses a secret.
type SecretUser struct {
	store.App
	Online bool // whether its machine is connected
}

// Seen changes whenever an app starts or stops using the secret, or someone replaces it, so
// that whoever confirms its replacement can say what they saw.
func (u SecretUses) Seen() string { return seenUses(u.Secret, u.Users) }

func seenUses(secret Secret, users []SecretUser) string {
	things := []string{fmt.Sprintf("version %d of the secret %s", secret.Version, secret.ID)}
	for i := range users {
		things = append(things, "app "+users[i].ID)
	}
	return digestOf(things)
}

func usersOf(using []store.App, machines []access.Machine) []SecretUser {
	users := make([]SecretUser, 0, len(using))
	for i := range using {
		users = append(users, SecretUser{using[i], isOnline(machines, using[i].Machine.Fingerprint)})
	}
	return users
}

// SecretUses describes which apps use a secret. It needs what replacing the secret needs,
// and fails as that does.
func (m *Manager) SecretUses(ctx context.Context, by access.Identity, project, name string) (SecretUses, error) {
	target := secretTarget(project, name)
	if _, err := m.control.ProjectNeeding(ctx, by, permissions[app.ReplaceSecret], access.ActionReplaceSecret, project, target); err != nil {
		return SecretUses{}, err
	}
	var using []store.App
	secret, err := m.control.InProject(ctx, by, access.ActionReplaceSecret, project, target, func(view store.View, found store.Project) (Secret, error) {
		secret, err := view.Secret(ctx, found.ID, name)
		if err != nil {
			return Secret{}, err
		}
		using, err = view.AppsUsing(ctx, project, name)
		return secret, err
	})
	if errors.Is(err, store.ErrNotFound) {
		return SecretUses{}, ErrSecretNotFound
	}
	if err != nil {
		return SecretUses{}, err
	}
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return SecretUses{}, err
	}
	return SecretUses{Project: project, Secret: secret, Users: usersOf(using, machines)}, nil
}

// Replacement is what a person wants when they replace a secret.
type Replacement struct {
	Value app.Hidden
	Seen  string // what SecretUses.Seen returned when they confirmed it
	// SkipOffline says that the apps of machines that are not connected do not get the new
	// value, and that the others do.
	SkipOffline bool
}

// StartedReplacement is the operation that replaces a secret.
type StartedReplacement struct {
	Operation
	// Shown is the value, if someone asked to see it. As with NewSecret, ReplaceSecret never
	// sets it.
	Shown app.Hidden
}

// ReplaceSecret gives a secret another value, and starts the operation that gives it to
// the apps that use the secret, which it returns. Each of them has a part of it. An app
// that runs gets a new container, and one that is stopped, or a job, gets the value for its
// next start. A job that runs has no part: it goes on with what it received, and gets the
// value together with the order to run it again. It needs admin permission over the project.
//
// It returns access.ErrProjectNotFound and ErrSecretNotFound as Secret does, and changes
// nothing if it returns an error: a BusyError if the secret is being replaced or if an app
// that uses it has an operation that did not end and does not run a job,
// ErrSecretUsesChanged if something else than what was confirmed would happen,
// ErrMachineOffline if the machine of one is not connected, a DriftError if one is not as
// Nori recorded it, and a ValueForAppError if the value is too large for one. The audit log
// has what was accepted or denied.
func (m *Manager) ReplaceSecret(ctx context.Context, by access.Identity, project, name string, wanted Replacement) (StartedReplacement, error) {
	for range attempts {
		// As in changeApp, asking the machines comes before the transaction.
		seen, err := m.withStates(ctx, func() ([]store.App, error) { return m.control.View(by).AppsUsing(ctx, project, name) })
		if err != nil {
			return StartedReplacement{}, err
		}
		started, err := m.replaceAsSeen(ctx, by, project, name, wanted, seen)
		if !errors.Is(err, errTouched) {
			return started, err
		}
	}
	return m.replaceAsSeen(ctx, by, project, name, wanted, nil)
}

// replaceAsSeen does what ReplaceSecret does, for apps as their machines just said that
// they are. It returns errTouched if Nori did something to one since. Without what the
// machines said, only they find out whether an app has drift, before they begin.
func (m *Manager) replaceAsSeen(ctx context.Context, by access.Identity, project, name string, wanted Replacement, seen []App) (StartedReplacement, error) {
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return StartedReplacement{}, err
	}
	started, err := m.control.ChangeProject(ctx, by, permissions[app.ReplaceSecret], access.ActionReplaceSecret, project, secretTarget(project, name),
		func(change *store.ProjectChange) (StartedReplacement, error) {
			secret, err := change.Secret(ctx, name)
			if errors.Is(err, store.ErrNotFound) {
				return StartedReplacement{}, ErrSecretNotFound
			}
			if err != nil {
				return StartedReplacement{}, err
			}
			using, err := change.AppsUsing(ctx, secret.ID)
			if err != nil {
				return StartedReplacement{}, err
			}
			users := usersOf(using, machines)
			if err := refuseReplacement(ctx, change, secret, users, wanted, seen); err != nil {
				return StartedReplacement{}, err
			}
			var to store.Receivers
			for i := range users {
				switch {
				case !users[i].Online:
					to.Outdated = append(to.Outdated, users[i].App)
				case users[i].RunsJob():
					to.Running = append(to.Running, users[i].App)
				default:
					to.Parts = append(to.Parts, users[i].App)
				}
			}
			started, err := change.ReplaceSecret(ctx, secret, wanted.Value, to)
			if err != nil {
				return StartedReplacement{}, err
			}
			if err := checkFits(ctx, change, using); err != nil { // which undoes it all, as each error here does
				return StartedReplacement{}, err
			}
			for i := range started.Parts {
				if started.Parts[i].Awaited, err = awaitedBy(ctx, change, started.Parts[i]); err != nil {
					return StartedReplacement{}, err
				}
			}
			return StartedReplacement{Operation: started}, nil
		})
	if err != nil {
		return StartedReplacement{}, err
	}
	m.beginParts(started.Operation)
	return started, nil
}

// refuseReplacement says why a secret cannot be replaced now, if it cannot.
func refuseReplacement(ctx context.Context, change *store.ProjectChange, secret Secret, users []SecretUser, wanted Replacement, seen []App) error {
	if secret.Replacer != "" {
		return access.RefusedError{Reason: BusyError{What: "the secret " + secret.Name, Operation: secret.Replacer}}
	}
	for i := range users {
		if users[i].RunsJob() {
			continue // it received the secret, and does not need it anymore
		}
		unfinished, err := change.UnfinishedOperation(ctx, users[i].ID)
		if err == nil {
			return access.RefusedError{Reason: BusyError{What: "the app " + users[i].FullName(), Operation: cmp.Or(unfinished.PartOf, unfinished.ID)}}
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	if seenUses(secret, users) != wanted.Seen {
		return access.RefusedError{Reason: ErrSecretUsesChanged}
	}
	if offline := offlineOf(users); len(offline) > 0 && !wanted.SkipOffline {
		return access.RefusedError{Reason: UsersOfflineError{offline}}
	}
	if seen == nil {
		return nil
	}
	for i := range users {
		if !users[i].Online || users[i].RunsJob() {
			continue
		}
		asked := slices.IndexFunc(seen, func(a App) bool { return a.ID == users[i].ID })
		if asked < 0 || !isUntouched(seen[asked].App, users[i].App) {
			return errTouched
		}
		if drift := seen[asked].Drift; len(drift) > 0 {
			return access.RefusedError{Reason: DriftError{app.DriftError{Drift: drift}, users[i].FullName()}}
		}
	}
	return nil
}

// offlineOf returns the names of the machines of these apps that are not connected.
func offlineOf(users []SecretUser) []string {
	var machines []string
	for i := range users {
		if !users[i].Online {
			machines = append(machines, users[i].Machine.Name)
		}
	}
	slices.Sort(machines)
	return slices.Compact(machines)
}

// UsersOfflineError is an ErrMachineOffline that says which machines of the apps that use a
// secret are not connected.
type UsersOfflineError struct{ Machines []string }

func (e UsersOfflineError) Error() string {
	machines := strings.Join(e.Machines, " and ")
	return fmt.Sprintf("apps on %s use the secret, and %s %s not online, so nothing changed", machines, machines, isOrAre(e.Machines))
}

// Is reports whether target is ErrMachineOffline.
func (UsersOfflineError) Is(target error) bool { return target == ErrMachineOffline }

// ValueForAppError means that an app cannot receive the value of a secret where its
// document puts it.
type ValueForAppError struct {
	App string // its full name
	err error
}

func (e ValueForAppError) Error() string {
	return fmt.Sprintf("the app %s cannot have it: %s", e.App, e.err)
}

func (e ValueForAppError) Unwrap() error { return e.err }

// checkFits returns a ValueForAppError if the value that a secret has now is too large for
// one of the apps that use it.
func checkFits(ctx context.Context, change *store.ProjectChange, using []store.App) error {
	for i := range using {
		document, operation, err := nextOf(ctx, change, using[i])
		if err != nil {
			return err
		}
		sizes, err := change.SizesOfSecrets(ctx, operation)
		if err != nil {
			return err
		}
		err = document.CheckSecrets(sizes)
		if _, ok := errors.AsType[app.InvalidError](err); ok {
			return ValueForAppError{using[i].FullName(), err}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// nextOf returns the whole document with which an app starts the next time, and the ID of
// the operation that gave it to the app.
func nextOf(ctx context.Context, change *store.ProjectChange, a store.App) (document app.Document, operation string, err error) {
	if a.RunsJob() {
		running, err := change.UnfinishedOperation(ctx, a.ID)
		if err != nil {
			return app.Document{}, "", err
		}
		if running.Document != nil { // which is the revision that the job has from then on
			document, err = change.GivenDocument(ctx, running)
			if err != nil {
				return app.Document{}, "", err
			}
			return document, running.ID, nil
		}
	}
	if a.Revision != nil {
		operation = a.Revision.Operation
	}
	document, err = change.Document(ctx, a)
	if err != nil {
		return app.Document{}, "", err
	}
	return document, operation, nil
}

// SecretResult is what the replacement of a secret did to an app that uses it.
type SecretResult string

// The results.
const (
	// SecretReplacing means that the machine of the app did not end its part.
	SecretReplacing SecretResult = "replacing"
	// SecretUpdated means that the app runs with the new value.
	SecretUpdated SecretResult = "updated"
	// SecretNotReady means that the app has the new value, and did not become ready with it.
	SecretNotReady SecretResult = "not-ready"
	// SecretPrepared means that the app gets the new value the next time that it starts.
	SecretPrepared SecretResult = "prepared"
	// SecretOutdated means that the app did not get the new value or, if it is Unrestored, that
	// nobody knows whether it did. It gets that once it is applied again. This does not say
	// which one it has until then: an earlier replacement can have left that uncertain too.
	SecretOutdated SecretResult = "outdated"
	// SecretUnknown means that nobody knows which value the app has.
	SecretUnknown SecretResult = "unknown"
)

// ReplacedApp says what the replacement of a secret did to an app.
type ReplacedApp struct {
	ID, Name, Machine string
	Result            SecretResult
	Reason            string // for a person, unless the app runs with the new value
	Unrestored        bool   // the one of app.Outcome, with which an outdated app can also have the new value
}

// ReplacedApps says what an operation that replaces a secret did to each app that used it
// then, by name.
func ReplacedApps(o Operation) []ReplacedApp {
	if !o.ReplacesSecret() {
		return nil
	}
	apps := make([]ReplacedApp, 0, len(o.Parts)+len(o.WithoutPart))
	for i := range o.Parts {
		part := &o.Parts[i]
		replaced := ReplacedApp{part.App.ID, part.App.Name, part.App.Machine.Name, resultOfPart(*part), part.Reason, part.Unrestored}
		switch {
		case replaced.Result != SecretPrepared:
		case part.App.Document.Job:
			replaced.Reason = "it is a job, and gets the new value the next time that it runs"
		default:
			replaced.Reason = "it is stopped, and gets the new value once it starts"
		}
		apps = append(apps, replaced)
	}
	for _, a := range o.WithoutPart {
		if a.Runs {
			apps = append(apps, ReplacedApp{a.ID, a.Name, a.Machine, SecretPrepared, "it is a job that runs now with the value from before, and gets the new value the next time that it runs", false})
			continue
		}
		apps = append(apps, ReplacedApp{a.ID, a.Name, a.Machine, SecretOutdated, "its machine was offline", false})
	}
	slices.SortFunc(apps, func(a, b ReplacedApp) int { return strings.Compare(a.Name, b.Name) })
	return apps
}

func resultOfPart(part Operation) SecretResult {
	started := slices.ContainsFunc(part.Steps, func(s store.BegunStep) bool { return s.Step == app.Starting })
	switch part.Result {
	case app.Running:
		return SecretReplacing
	case app.Succeeded:
		if started {
			return SecretUpdated
		}
		return SecretPrepared
	case app.Failed, app.Cancelled, app.Undone:
		if started && !part.Unrestored {
			return SecretNotReady
		}
		return SecretOutdated
	case app.Unknown, app.Abandoned:
		return SecretUnknown
	default:
		return SecretUnknown
	}
}
