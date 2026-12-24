package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Operation is what the server knows of an operation. The result is app.Unknown while
// the machine may be doing it, and the server cannot ask.
type Operation = store.Operation

// ErrOperationNotFound means that no operation has an ID, or that the access token
// does not cover its project. The caller never learns which.
var ErrOperationNotFound = errors.New("there is no operation with this ID, or the access token does not cover its project")

// Agents reaches the agents of the machines.
type Agents interface {
	// Of returns the agent of a machine, by the fingerprint of its certificate. It
	// returns ErrMachineOffline if the machine is not connected. The agent is another
	// one after each connection, and one whose connection ended answers nothing.
	Of(machine trust.Fingerprint) (Agent, error)
	// Disconnect ends every connection of a machine that was removed.
	Disconnect(machine trust.Fingerprint)
}

// Agent is the agent of a machine during one connection. The type link.Apps says how
// an operation goes, and what the agent does at each call.
type Agent interface {
	Accept(ctx context.Context, order app.Order) error
	Allow(ctx context.Context, operation string, confidential app.Confidential) error
	Cancel(ctx context.Context, operation string) error
	StopJob(ctx context.Context, operation string) error
	Progress(ctx context.Context, operation string, seen int) (app.Progress, error)
	CloseOperation(ctx context.Context, operation string) error
	// UsedPorts returns which of these ports of app.Loopback something of the machine
	// has now.
	UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error)
	States(ctx context.Context, recorded app.Recorded) (app.Statuses, error)
	// Logs returns lines of the log of an app of the machine. It returns
	// app.ErrLogsUnreadable if the machine cannot read them.
	Logs(ctx context.Context, query app.LogQuery) (app.Logs, error)
	// FollowLogs begins to follow the log of an app of the machine after a position, or
	// from now on without one. It fails as Logs does, and so does the stream. Both fail
	// with ErrMachineOffline once the connection ends. The caller closes the stream.
	FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition) (LogStream, error)
	// CheckAgain ends the connection, for a reason that the log says. When the agent
	// connects again, the server finds out whether it still has everything.
	CheckAgain(why error)
}

// LogStream gives the lines of a log as an app writes them.
type LogStream interface {
	// Next waits for the next line, and says whether something after it is here already.
	// It always fails in the end, because an app can always write more.
	Next() (line app.LogLine, more bool, err error)
	Close()
}

// Operation describes the operation with an ID. It returns ErrOperationNotFound if
// there is none that the access token covers.
func (m *Manager) Operation(ctx context.Context, by access.Identity, id string) (Operation, error) {
	found, err := m.control.View(by).Operation(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return Operation{}, m.control.NotFound(ctx, by, access.ActionReadOperation, id, ErrOperationNotFound)
	}
	if err != nil {
		return Operation{}, err
	}
	return m.now(found), nil
}

// ErrTooLate means that an operation cannot be cancelled anymore.
var ErrTooLate = errors.New("it is too late to cancel the operation, and nothing changed")

// Cancel cancels an operation, and returns it. It needs the permission that starting the
// operation needs. An operation that its machine did not begin ends at once. Otherwise
// the machine hears it, now or when it connects again, and the operation ends as
// app.Cancelled unless it began to replace what runs before that. One that only runs a job
// replaces nothing, and ends like that until the job ends.
//
// It returns ErrOperationNotFound if there is no such operation that the access token
// covers, an access.DeniedError if the permission is not enough, and ErrTooLate if the
// operation ended, began to replace what runs or removes a project. It records in the audit
// log what it accepted or denied.
func (m *Manager) Cancel(ctx context.Context, by access.Identity, id string) (Operation, error) {
	found, err := m.control.View(by).Operation(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return Operation{}, m.control.NotFound(ctx, by, access.ActionCancelOperation, id, ErrOperationNotFound)
	}
	if err != nil {
		return Operation{}, err
	}
	by = by.Changing(cmp.Or(found.PartOf, found.ID))
	if found.Action == app.RemoveProject {
		return Operation{}, m.refuseToCancelRemoval(ctx, by, found)
	}
	if found.Action == app.Import || isOfImport(found) {
		return m.cancelImport(ctx, by, found)
	}
	project := found.App.Project.Name
	// What the operation is about is an app, a volume or a secret.
	target := app.FullName(project, cmp.Or(found.App.Name, found.Deletes.Name, found.Replaces.Name))
	cancelled, err := m.control.ChangeProject(ctx, by, permissions[found.Action], access.ActionCancelOperation, project, target,
		func(change *store.ProjectChange) (Operation, error) {
			if err := by.MayCancel(found.Document); err != nil {
				return Operation{}, err
			}
			cancelled, err := cancel(ctx, change, id)
			if errors.Is(err, store.ErrNotFound) {
				return Operation{}, access.RefusedError{Reason: ErrTooLate} // it ended
			}
			return cancelled, err
		})
	switch {
	case errors.Is(err, ErrTooLate), errors.Is(err, access.ErrReserved), errors.Is(err, access.ErrPartlyRemoved):
		return Operation{}, m.whyTooLate(ctx, by, id, err) // every operation ends before the removal of its project begins
	case err != nil:
		return Operation{}, err
	}
	m.tell(cancelled)
	return m.now(cancelled), nil
}

// refuseToCancelRemoval returns why the removal of a project is not cancelled, as Cancel
// does. It is never in time, and like starting it, it needs admin permission over the
// whole installation to hear that.
func (m *Manager) refuseToCancelRemoval(ctx context.Context, by access.Identity, removal Operation) error {
	_, err := m.control.ChangeInstallation(ctx, by, access.ActionCancelOperation, removal.App.Project.Name,
		func(*store.InstallationChange) (Operation, error) {
			return Operation{}, access.RefusedError{Reason: fmt.Errorf("%w: removing a project stops its apps at once", ErrTooLate)}
		})
	if errors.Is(err, ErrTooLate) {
		return m.whyTooLate(ctx, by, removal.ID, err)
	}
	return err
}

// cancel records that someone cancelled an operation of a project, and ends it if its
// machine did not begin. It returns ErrTooLate if it is too late for that, and
// store.ErrNotFound if the operation ended.
func cancel(ctx context.Context, change *store.ProjectChange, id string) (Operation, error) {
	return change.ChangeOperation(ctx, id, func(change *store.OperationChange) error { return cancelUnfinished(ctx, change) })
}

func cancelUnfinished(ctx context.Context, change *store.OperationChange) error {
	operation := change.Operation
	switch {
	case len(operation.Parts) > 0:
		return cancelParts(ctx, change)
	case replaces(operation) && operation.Action != app.Run:
		return access.RefusedError{Reason: fmt.Errorf("%w: %s", ErrTooLate, whatBegan(operation))}
	case !operation.Allowed:
		return end(ctx, change, app.Outcome{Result: app.Cancelled})
	default:
		return change.Cancel(ctx)
	}
}

// whatBegan says why it is too late to cancel an operation that began to replace what
// runs.
func whatBegan(operation Operation) string {
	switch {
	case operation.Action == app.DeleteVolume:
		return "it began to delete the data"
	case operation.Action == app.ReplaceSecret && len(operation.Parts) > 0:
		return "it began to change the container of each app that uses the secret"
	case operation.Run != 0:
		return "it began to run the job. To stop only the job: nori app stop " + operation.App.FullName()
	default:
		return "it began to change the container of the app"
	}
}

// whyTooLate adds to ErrTooLate how the operation ended, if it did.
func (m *Manager) whyTooLate(ctx context.Context, by access.Identity, id string, refused error) error {
	now, err := m.control.View(by).Operation(ctx, id)
	if err != nil || now.EndedAt.IsZero() {
		return refused
	}
	return fmt.Errorf("%w: it ended already, and its result is %s", ErrTooLate, now.Result)
}

// tell tells the machine of an operation that someone cancelled it or stopped its job, if
// the operation did not end and the machine is connected, and the machines of its parts
// too. A connection that comes later finds what was recorded, also if the server is
// stopping now.
func (m *Manager) tell(operation Operation) {
	for i := range operation.Parts {
		m.tell(operation.Parts[i])
	}
	if !operation.EndedAt.IsZero() || !operation.CancelRequested && !operation.StopRequested {
		return
	}
	_ = m.work.Go(func(ctx context.Context) { //nolint:errcheck // see above
		agent, err := m.agents.Of(operation.App.Machine.Fingerprint)
		if err == nil {
			m.insist(ctx, agent, operation, func() error { return tellAgent(ctx, agent, operation) })
		}
	})
}

// tellAgent tells an agent what people asked of an operation since it began.
func tellAgent(ctx context.Context, agent Agent, operation Operation) error {
	if operation.CancelRequested {
		return agent.Cancel(ctx, operation.ID) // which stops its job too
	}
	if operation.StopRequested {
		return agent.StopJob(ctx, operation.ID)
	}
	return nil
}

// permissions are the ones over its project that starting each action needs, and so does
// canceling it. If the operation relaxes a protection, both need more (access.Identity).
// Removing a project is missing, because nobody can cancel it, and so are an import and its
// parts, which need admin permission over the installation.
var permissions = map[app.Action]access.Permission{
	app.Create:        access.PermissionAdmin,
	app.Change:        access.PermissionAdmin,
	app.GoBack:        access.PermissionAdmin,
	app.UpdateImage:   access.PermissionAdmin,
	app.Start:         access.PermissionOperate,
	app.Stop:          access.PermissionOperate,
	app.Restart:       access.PermissionOperate,
	app.Run:           access.PermissionOperate,
	app.Apply:         access.PermissionOperate,
	app.Remove:        access.PermissionAdmin,
	app.DeleteVolume:  access.PermissionAdmin,
	app.ReplaceSecret: access.PermissionAdmin,
}

// Resume ends the operations that no machine was let begin before the server stopped.
// The other ones go on when their machines connect, and so do imports.
func (m *Manager) Resume(ctx context.Context) error {
	unfinished, err := m.control.UnfinishedOperations(ctx)
	if err != nil {
		return err
	}
	for i := range unfinished {
		if unfinished[i].Allowed || len(unfinished[i].Parts) > 0 || isOfImport(unfinished[i]) {
			continue
		}
		err := m.control.ChangeOperation(ctx, unfinished[i].ID, func(change *store.OperationChange) error {
			return end(ctx, change, notBegun("the server stopped before the machine could begin, and nothing changed"))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// notBegun is the outcome of an operation that its machine never began, and never
// will.
func notBegun(reason string) app.Outcome { return app.Outcome{Result: app.Failed, Reason: reason} }

// Connected goes on with the operations of a machine whose agent connected, which has
// these ones. It returns before they end.
func (m *Manager) Connected(ctx context.Context, machine trust.Fingerprint, agent Agent, kept app.Kept) error {
	unfinished, err := m.control.UnfinishedOperationsOf(ctx, machine)
	if err != nil {
		return err
	}
	counts, imports := map[string]bool{}, map[string]bool{}
	for i := range unfinished {
		operation := unfinished[i]
		counts[operation.ID] = true
		if !operation.Allowed {
			if isOfImport(operation) {
				imports[operation.PartOf] = true
			}
			continue // carryOut decides about it at this moment
		}
		if err := m.work.Go(func(ctx context.Context) { m.follow(ctx, agent, operation) }); err != nil {
			return err
		}
	}
	for id := range kept {
		if counts[id] {
			continue
		}
		if err := agent.CloseOperation(ctx, id); err != nil {
			return err
		}
	}
	for id := range imports {
		if err := m.work.Go(func(ctx context.Context) { m.goOnWithImport(ctx, id) }); err != nil {
			return err
		}
	}
	return nil
}

// carryOut makes the machine of an operation do it, and records how it ends.
func (m *Manager) carryOut(ctx context.Context, operation Operation) {
	if agent, allowed := m.allow(ctx, operation); allowed {
		m.follow(ctx, agent, operation)
	}
}

// allow records that the machine of an operation can begin it, and returns the agent to
// follow. The machine changes nothing before it wrote the order down and the server
// recorded that. So until then, whatever fails is known to have changed nothing, and ends
// the operation. It is not allowed either if the next connection has to go on with it.
func (m *Manager) allow(ctx context.Context, operation Operation) (agent Agent, allowed bool) {
	machine := operation.App.Machine
	agent, refused := m.offer(ctx, operation)
	if ctx.Err() != nil {
		return nil, false // the server ends the operation when it starts again
	}
	waits := false // for the machine to connect again
	recorded := m.record(ctx, operation, func(change *store.OperationChange) error {
		if refused == "" && !m.isConnected(machine, agent) {
			refused = wentOffline
		}
		// The next connection begins it, and can have done that already.
		if waits = refused != "" && isOfImport(operation) && (refused == wentOffline || change.Operation.Allowed); waits {
			return nil
		}
		if refused == "" {
			// Without this, the machine could begin what it can never finish.
			if _, err := confidentialFor(ctx, change); err != nil {
				slog.Error("could not read what an operation needs", "operation", operation.ID, "error", err)
				refused = couldNotLet
				if unreadable, ok := errors.AsType[unreadableError](err); ok {
					refused = unreadable.what + ", so the machine did not begin, and nothing changed. Before you try again, " + unreadable.repair
				}
			}
		}
		if refused != "" {
			return end(ctx, change, notBegun(refused))
		}
		return change.Allow(ctx)
	})
	// The machine can have connected again since.
	agent, err := m.agents.Of(machine.Fingerprint)
	if err != nil || waits {
		return nil, false // the next connection finds what was recorded
	}
	if !recorded || refused != "" {
		m.close(ctx, agent, operation)
		return nil, false
	}
	return agent, true
}

// wentOffline is why an operation failed if its machine left at the last moment.
const wentOffline = "the machine went offline before it could begin, and nothing changed"

// couldNotLet is why an operation failed if the server could not read what it needs.
const couldNotLet = "the server could not let the machine begin, and nothing changed. The log of the server says why"

// offer gives an operation to the agent of its machine, which does nothing yet. It
// returns why the machine did not take it, or nothing if it did. An operation that gives
// the app again what it has can come with the document of the app in outline. The whole one
// is read here, and not in the change that started it, because the other changes wait for
// that one.
func (m *Manager) offer(ctx context.Context, operation Operation) (agent Agent, refused string) {
	machine := operation.App.Machine
	agent, err := m.agents.Of(machine.Fingerprint)
	if err != nil {
		return nil, wentOffline
	}
	if operation.GivesAgain() {
		whole, err := m.control.UnfinishedOperation(ctx, operation.ID)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, store.ErrNotFound) { // which means that it ended
				slog.Error("could not read what an operation needs", "operation", operation.ID, "error", err)
			}
			return nil, couldNotLet
		}
		operation.App.Document = whole.App.Document
	}
	order := orderOf(operation)
	if operation.Action.NeedsNoDrift() {
		recorded := m.unitOf(operation.App)
		order.Recorded = &recorded
	}
	err = agent.Accept(ctx, order)
	if err == nil {
		return agent, ""
	}
	if ctx.Err() == nil {
		slog.Error("a machine did not accept an operation", "machine", machine.Name, "operation", operation.ID, "error", err)
	}
	if !m.isConnected(machine, agent) {
		return nil, wentOffline
	}
	return nil, "the machine did not accept the operation, and nothing changed. The logs of the server and of the agent say why"
}

// orderOf is what the machine of an operation is asked to do. The app is still as it
// was when the operation was accepted, because it has only one at a time. The document
// has the ports that Nori chose too, because the machine chooses none.
func orderOf(operation Operation) app.Order {
	order := app.Order{
		Operation: operation.ID, Action: operation.Action, App: operation.App.App, Run: operation.Run,
		Volumes: placedOf(operation.Volumes), Volume: operation.Deletes.ID, Dependencies: operation.Awaited,
		Apps: operation.Removes, DeleteVolumes: operation.DeletesVolumes,
		Images: slices.Sorted(maps.Keys(operation.Images)),
	}
	if isOfImport(operation) {
		order.Import, order.Image = operation.PartOf, operation.Image
	}
	if operation.Document != nil {
		document := operation.Document.WithPorts(operation.App.ChosenPorts)
		order.Document = &document
	}
	switch operation.Action {
	case app.Start, app.Restart, app.Change, app.GoBack, app.UpdateImage:
		order.ReadyTimeout = operation.App.Document.ReadyTimeout
	case app.Apply, app.ReplaceSecret: // which run no job
		order.Stopped = !operation.App.ShouldRun
	case app.Create, app.Run, app.Stop, app.Remove, app.DeleteVolume, app.RemoveProject, app.Import, app.Download: // no revision from before has to become ready
	}
	if operation.GivesAgain() {
		of := operation.App
		document := of.Document.WithPorts(of.ChosenPorts)
		order.Document, order.Volumes = &document, placedAgain(of.Volumes)
		order.Image, order.Revision = of.Revision.Image, of.Revision.Operation
	}
	if !operation.Action.Changes() {
		return order
	}
	order.Stopped = !operation.App.ShouldRun && operation.Run == 0
	switch {
	case operation.BackTo != nil:
		order.Image = operation.BackTo.Image
	case app.IsSameImage(operation.Document.Image, operation.App.Document.Image):
		order.Image = operation.App.Revision.Image
	}
	return order
}

// confidentialFor returns what the machine of an operation needs for it at this moment,
// and whether someone cancelled the operation, which then needs nothing. If the server
// cannot read what it needs, the operation says so from now on, until this works. It
// returns store.ErrNotFound if the operation ended.
func (m *Manager) confidentialFor(ctx context.Context, operation Operation) (confidential app.Confidential, cancelled bool, err error) {
	var unread error
	err = m.control.ChangeOperation(ctx, operation.ID, func(change *store.OperationChange) error {
		cancelled = change.Operation.CancelRequested
		createsAnyway := isOfImport(change.Operation) && change.Operation.Action == app.Create
		if cancelled && !createsAnyway {
			return change.Explain(ctx, "")
		}
		confidential, unread = confidentialFor(ctx, change)
		if unread == nil {
			return change.Explain(ctx, "")
		}
		unreadable, ok := errors.AsType[unreadableError](unread)
		if !ok {
			return unread
		}
		return change.Explain(ctx, unreadable.whyItWaits(cmp.Or(operation.PartOf, operation.ID)))
	})
	if err != nil {
		return app.Confidential{}, false, err
	}
	if unread != nil {
		return app.Confidential{}, false, unread
	}
	return confidential, cancelled, nil
}

// unreadableError means that the server cannot read something that an operation needs,
// and that a person can repair that. The texts are for whoever sees the operation, so
// they have no part of what is confidential.
type unreadableError struct {
	what   string // that cannot be read, as a sentence
	repair string // what to do, as an order
	inUse  bool   // so that nobody can repair it before the operation ends
	err    error
}

// whyItWaits is the reason of an operation that does not go on.
func (e unreadableError) whyItWaits(operation string) string {
	if e.inUse {
		return e.what + ", so the machine waits, and cannot go on. Cancel the operation: nori operation cancel " + operation + ". Then " + e.repair
	}
	return e.what + ", so the machine waits. To go on, " + e.repair
}

func (e unreadableError) Error() string { return e.err.Error() }

func (e unreadableError) Unwrap() error { return e.err }

// confidentialFor returns what the machine of an operation needs for it, and nobody may
// see. It is what the project has at this moment. It returns an unreadableError if the
// server has that, and cannot read it.
func confidentialFor(ctx context.Context, change *store.OperationChange) (app.Confidential, error) {
	operation := change.Operation
	if replaces(operation) {
		return app.Confidential{}, nil // the machine has all that it needs
	}
	secrets, err := change.Secrets(ctx)
	if unreadable, ok := errors.AsType[store.UnreadableSecretError](err); ok {
		name := app.FullName(operation.App.Project.Name, unreadable.Name)
		return app.Confidential{}, unreadableError{
			what:   fmt.Sprintf("the server cannot read the secret %s of the project %s", unreadable.Name, operation.App.Project.Name),
			repair: "replace the secret: nori secret replace " + name,
			inUse:  true,
			err:    err,
		}
	}
	if err != nil {
		return app.Confidential{}, err
	}
	confidential := app.Confidential{Secrets: secrets}
	if operation.Action == app.Download {
		if confidential.Registries, err = credentialsForImages(ctx, change); err != nil {
			return app.Confidential{}, err
		}
		return confidential, nil
	}
	if !operation.Action.Downloads() && !operation.RunsAnew {
		return confidential, nil
	}
	document := operation.Document
	if document == nil { // the app gets again the one that it has
		document = &operation.App.Document
	}
	registry, err := app.RegistryOf(document.Image)
	if err != nil {
		return app.Confidential{}, err
	}
	credential, found, err := credentialFor(ctx, change, registry)
	_, unreadable := errors.AsType[unreadableError](err)
	switch {
	case (found || unreadable) && mayDownloadNothing(operation):
		return app.Confidential{Secrets: secrets, RegistryLater: true}, nil
	case err != nil:
		return app.Confidential{}, err
	case found:
		confidential.Registry = &credential
	}
	return confidential, nil
}

// mayDownloadNothing reports whether the machine of an operation can have the image already
// that the operation gives to its app. Only the machine knows, and it says that it does not
// when it begins to download.
func mayDownloadNothing(operation Operation) bool {
	hadIt := operation.GivesAgain() || operation.Action == app.GoBack || isOfImport(operation)
	return hadIt && !slices.ContainsFunc(operation.Steps, func(begun store.BegunStep) bool { return begun.Step == app.Downloading })
}

// credentialFor returns the credential that the project of an operation has for a
// registry, and whether it has one, because the image can be public. It fails as
// confidentialFor does.
func credentialFor(ctx context.Context, change *store.OperationChange, registry string) (credential app.RegistryCredential, found bool, err error) {
	credential, err = change.RegistryCredential(ctx, registry)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return app.RegistryCredential{}, false, nil
	case errors.Is(err, store.ErrUnreadable):
		project := change.Operation.App.Project.Name
		of := project + " " + registry
		unreadable := unreadableError{
			what:   fmt.Sprintf("the server cannot read the credential of the project %s for %s", project, registry),
			repair: "replace it: nori registry replace " + of + ", or delete it: nori registry remove " + of,
			err:    err,
		}
		if change.Operation.Action == app.Download { // nothing can change the project before that ends
			unreadable.repair, unreadable.inUse = "import the project again", true
		}
		return app.RegistryCredential{}, false, unreadable
	case err != nil:
		return app.RegistryCredential{}, false, err
	default:
		return credential, true, nil
	}
}

// replaces reports whether an operation began a step that replaces what runs. Until then,
// it can be cancelled, and a machine that was interrupted begins again, also with the
// download. After that, the machine goes on with what it has.
func replaces(operation Operation) bool {
	return slices.ContainsFunc(operation.Steps, func(begun store.BegunStep) bool { return begun.Step.Replaces() })
}

const (
	// retryInterval is how long the server waits before it does again what did not
	// work.
	retryInterval = time.Second
	// shortestInterval is how long it waits after an answer without news. An agent
	// takes seconds to give one, but someone else can control its machine.
	shortestInterval = 50 * time.Millisecond
)

// follow tells an agent that an operation still counts, and records what it says of
// the operation until it ends. If the connection ends first, nobody knows how the
// operation goes, and the next connection follows it. Two can follow the same one at
// the same time, because all that they do can be done again.
func (m *Manager) follow(ctx context.Context, agent Agent, operation Operation) {
	defer memory.GiveBackSoon() // the document of an app can have megabytes
	if operation.StopRequested && !m.insist(ctx, agent, operation, func() error { return agent.StopJob(ctx, operation.ID) }) {
		return
	}
	goesOn, credentialLater := m.letGoOn(ctx, agent, operation)
	if !goesOn {
		return
	}
	// The agent counts its own steps. If it is from a backup, they can be other ones than the
	// server has, so what it began has to be heard once in each connection.
	for seen, stuck := 0, ""; ; {
		var progress app.Progress
		answered := m.insist(ctx, agent, operation, func() (err error) {
			progress, err = progressOf(ctx, agent, operation, seen)
			return err
		})
		if !answered {
			return
		}
		if len(progress.Steps) <= seen && progress.Stuck == stuck && progress.Outcome == nil {
			wait(ctx, shortestInterval)
			continue
		}
		recorded := m.record(ctx, operation, func(change *store.OperationChange) error {
			if err := change.Begin(ctx, progress.Steps); err != nil {
				return err
			}
			if progress.Outcome == nil {
				return change.Explain(ctx, progress.Stuck)
			}
			if progress.Outcome.Result == app.Cancelled && !change.Operation.CancelRequested {
				return end(ctx, change, app.Outcome{Result: app.Failed, Reason: "the machine says that the operation was cancelled, and nobody asked for that"})
			}
			return end(ctx, change, *progress.Outcome)
		})
		if progress.Outcome != nil || !recorded {
			m.close(ctx, agent, operation)
			if operation.Action == app.Download {
				m.goOnWithImport(ctx, operation.PartOf)
			}
			return
		}
		seen, stuck = max(seen, len(progress.Steps)), progress.Stuck
		if credentialLater && slices.Contains(progress.Steps, app.Downloading) {
			if goesOn, credentialLater = m.letGoOn(ctx, agent, operation); !goesOn {
				return
			}
		}
	}
}

// letGoOn tells an agent that an operation still counts, with what it needs at this
// moment. It reports whether the operation goes on, which it does not if it ended, or if
// the connection did. The agent can need the credential of the registry later, once it
// downloads the image, and this tells it again then.
func (m *Manager) letGoOn(ctx context.Context, agent Agent, operation Operation) (goesOn, credentialLater bool) {
	ended := false
	told := m.insist(ctx, agent, operation, func() error {
		confidential, cancelled, err := m.confidentialFor(ctx, operation)
		if errors.Is(err, store.ErrNotFound) {
			ended = true // for the server, while the agent did not hear it
			return nil
		}
		if err != nil {
			return fmt.Errorf("could not read what the operation needs: %w", err)
		}
		if cancelled { // the machine has to hear it first, or it would begin without what it needs
			if err := agent.Cancel(ctx, operation.ID); err != nil {
				return err
			}
		}
		credentialLater = confidential.RegistryLater
		return agent.Allow(ctx, operation.ID, confidential)
	})
	if ended {
		m.close(ctx, agent, operation)
	}
	return told && !ended, credentialLater
}

// progressOf asks an agent how far an operation is. An operation whose result cannot be true
// ends as abandoned: the machine would only say the same again, and it can have done
// anything.
func progressOf(ctx context.Context, agent Agent, operation Operation, seen int) (app.Progress, error) {
	progress, err := agent.Progress(ctx, operation.ID, seen)
	if err == nil {
		err = checkOutcome(operation, progress.Outcome)
	}
	if !errors.Is(err, app.ErrWrongOutcome) {
		return progress, err
	}
	slog.Error("a machine does not say how an operation ended", "machine", operation.App.Machine.Name, "operation", operation.ID, "error", err)
	ended := abandoned(app.ErrWrongOutcome.Error() + ", and the log of the server says why")
	return app.Progress{Outcome: &ended}, nil
}

// checkOutcome returns why an operation cannot have ended like this, if it cannot, as an
// app.ErrWrongOutcome. Someone else can control the machine that says it.
func checkOutcome(operation Operation, outcome *app.Outcome) error {
	action := operation.Action
	switch {
	case outcome == nil:
		return nil
	case action == app.Download && outcome.Applied && !maps.EqualFunc(operation.Images, outcome.Images, func(string, string) bool { return true }):
		return wrongOutcome("the machine does not say which version it has of each image")
	case outcome.Result == app.Undone && !action.Changes():
		return wrongOutcome("the machine says that it went back, and the operation has nothing to go back to")
	case outcome.Result == app.Cancelled && outcome.Applied && action != app.Run:
		return wrongOutcome("the machine says that the operation was cancelled and changed something, and only one that runs a job can be")
	case action.Downloads() && outcome.Applied && outcome.Image == "":
		return wrongOutcome("the machine does not say which version of the image the app has")
	case action.KeepsApp() && outcome.Applied && outcome.Unit == nil:
		return wrongOutcome("the machine does not say how it left the unit of the app")
	default:
		return nil
	}
}

func wrongOutcome(why string) error { return fmt.Errorf("%w: %s", app.ErrWrongOutcome, why) }

// insist asks something of an agent until it works, and reports whether it did before
// the connection ended.
func (m *Manager) insist(ctx context.Context, agent Agent, operation Operation, ask func() error) bool {
	machine := operation.App.Machine
	for complained := false; ; wait(ctx, retryInterval) {
		err := ask()
		switch {
		case err == nil:
			return true
		case ctx.Err() != nil || !m.isConnected(machine, agent):
			return false
		case errors.Is(err, app.ErrUnknownOperation):
			agent.CheckAgain(err)
			return false
		case !complained:
			slog.Error("a machine does not say how an operation goes", "machine", machine.Name, "operation", operation.ID, "error", err)
			complained = true
		}
	}
}

// isConnected reports whether the server uses this agent for a machine.
func (m *Manager) isConnected(machine store.Machine, agent Agent) bool {
	now, err := m.agents.Of(machine.Fingerprint)
	return err == nil && now == agent
}

// close tells an agent that an operation ended for the server. If the agent does not
// hear it, the next connection tells it again.
func (m *Manager) close(ctx context.Context, agent Agent, operation Operation) {
	if err := agent.CloseOperation(ctx, operation.ID); err != nil && ctx.Err() == nil {
		slog.Error("could not tell a machine that an operation ended", "machine", operation.App.Machine.Name, "operation", operation.ID, "error", err)
	}
}

// wait waits for a while, or until ctx is done.
func wait(ctx context.Context, interval time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(interval):
	}
}

// record changes an operation, and tries again until it works. It reports whether it
// did, which it cannot if the operation ended, or if the server is stopping. Whoever
// follows the log of an app that the change removed hears that it is gone.
func (m *Manager) record(ctx context.Context, operation Operation, change func(*store.OperationChange) error) bool {
	for complained := false; ; wait(ctx, retryInterval) {
		var removed []string
		err := m.control.ChangeOperation(ctx, operation.ID, func(open *store.OperationChange) error {
			err := change(open)
			removed = open.RemovedApps
			return err
		})
		switch {
		case err == nil:
			m.followers.endOf(removed)
			return true
		case errors.Is(err, store.ErrNotFound) || ctx.Err() != nil:
			return false
		case !complained:
			slog.Error("could not record how an operation goes", "operation", operation.ID, "error", err)
			complained = true
		}
	}
}

// end ends an operation, and changes what the server keeps of the app to what the
// operation left. With the last part, the operation that it belongs to ends too.
func end(ctx context.Context, change *store.OperationChange, outcome app.Outcome) error {
	if err := settle(ctx, change, outcome); err != nil {
		return err
	}
	if err := change.End(ctx, outcome.Result, outcome.Reason); err != nil || change.Operation.PartOf == "" {
		return err
	}
	return endWhole(ctx, change)
}

// settle changes what the server keeps of the app, of the volume or of the project to what
// an operation left. Each action decides here what its outcomes mean. Nobody knows what an
// abandoned operation left, so its outcome says that it was applied, without an image. The
// server then keeps what a person wanted, but it never forgets an app or a volume that a
// machine can still have.
//
// An operation that was applied and that runs a job ran it.
func settle(ctx context.Context, change *store.OperationChange, outcome app.Outcome) error {
	if change.Operation.Run != 0 && !outcome.Applied {
		if err := change.ForgetRun(ctx); err != nil {
			return err
		}
	}
	if err := settleApp(ctx, change, outcome); err != nil {
		return err
	}
	if outcome.Unrestored {
		if err := change.MarkUnrestored(ctx); err != nil {
			return err
		}
	}
	if outcome.Unit == nil {
		return nil // the one from before counts, unless nobody knows, and then the machine shows it
	}
	return change.SetUnit(ctx, *outcome.Unit)
}

func settleApp(ctx context.Context, change *store.OperationChange, outcome app.Outcome) error {
	switch action := change.Operation.Action; action {
	case app.Create:
		if !outcome.Applied { // neither the app nor its new volumes exist on the machine
			if err := change.RemoveApp(ctx); err != nil {
				return err
			}
			return change.RemoveCreatedVolumes(ctx)
		}
		started := !isOfImport(change.Operation) || replaces(change.Operation) || outcome.Result == app.Abandoned
		if !started {
			if err := change.SetShouldRun(ctx, false); err != nil {
				return err
			}
			if err := change.ForgetRun(ctx); err != nil {
				return err
			}
		}
		if err := change.AddDataVolumes(ctx, outcome.DataFolders); err != nil {
			return err
		}
		return addRevision(ctx, change, outcome, started)
	case app.Import:
		return nil // its parts did all
	case app.Download:
		if outcome.Result != app.Succeeded {
			return nil
		}
		return change.KeepImages(ctx, outcome.Images)
	case app.Change, app.GoBack, app.UpdateImage:
		if outcome.Result == app.Abandoned {
			return nil // only the revision from before is known, and the machine can have the ports of both
		}
		if !outcome.Applied {
			if err := change.ReturnPorts(ctx); err != nil {
				return err
			}
		}
		if !outcome.Applied && !outcome.KeepsVolumes {
			return change.RemoveCreatedVolumes(ctx)
		}
		if err := change.AddDataVolumes(ctx, outcome.DataFolders); err != nil || !outcome.Applied {
			return err
		}
		if action == app.UpdateImage && outcome.Image == change.Operation.App.Revision.Image {
			return nil // there is no newer image, so the machine changed nothing
		}
		if err := addRevision(ctx, change, outcome, change.Operation.App.ShouldRun || change.Operation.Run != 0); err != nil {
			return err
		}
		return change.KeepPorts(ctx)
	case app.Start, app.Restart:
		if !outcome.Applied {
			return nil
		}
		if err := change.SetShouldRun(ctx, true); err != nil {
			return err
		}
		return change.MarkTried(ctx, outcome.Result == app.Succeeded)
	case app.Run:
		if !outcome.Applied {
			return nil
		}
		if change.Operation.RunsAnew && outcome.Result != app.Abandoned {
			if err := keepGivenAgain(ctx, change, outcome); err != nil {
				return err
			}
		}
		return change.MarkTried(ctx, outcome.Result == app.Succeeded)
	case app.Stop:
		if !outcome.Applied {
			return nil
		}
		return change.SetShouldRun(ctx, false)
	case app.Apply, app.ReplaceSecret:
		if change.Operation.ReplacesSecret() {
			return nil // each part decides about its app
		}
		if !outcome.Applied || outcome.Result == app.Abandoned {
			return nil // the machine shows whether the app is as it was recorded, unless it has older secrets
		}
		if err := keepGivenAgain(ctx, change, outcome); err != nil {
			return err
		}
		if !change.Operation.App.ShouldRun {
			return nil
		}
		return change.MarkTried(ctx, outcome.Result == app.Succeeded)
	case app.Remove:
		if !outcome.Applied || outcome.Result == app.Abandoned {
			return nil // what is left of it, if anything, can be removed again
		}
		return change.RemoveApp(ctx)
	case app.DeleteVolume:
		if !outcome.Applied || outcome.Result == app.Abandoned {
			return nil // it can be deleted again, also if the machine does not have it
		}
		return change.RemoveDeletedVolume(ctx)
	case app.RemoveProject:
		if outcome.Result != app.Succeeded {
			return nil // removing it again goes on with what is left
		}
		if change.Operation.PartOf != "" {
			return change.RemoveFromMachine(ctx)
		}
		return change.RemoveProject(ctx)
	default:
		return fmt.Errorf("nobody knows what the action %q leaves", action)
	}
}

// keepGivenAgain records what an app has of the revision that an operation gave it again.
func keepGivenAgain(ctx context.Context, change *store.OperationChange, outcome app.Outcome) error {
	if err := change.AddDataVolumes(ctx, outcome.DataFolders); err != nil {
		return err
	}
	if err := change.SetImage(ctx, outcome.Image, outcome.ImageHasCheck); err != nil {
		return err
	}
	if err := change.KeepPorts(ctx); err != nil {
		return err
	}
	return change.KeepSecrets(ctx)
}

// addRevision makes a revision of what an operation gave to its app, which was started
// with it or not.
func addRevision(ctx context.Context, change *store.OperationChange, outcome app.Outcome, tried bool) error {
	if err := change.AddRevision(ctx, outcome.Image, tried, tried && outcome.Result == app.Succeeded); err != nil {
		return err
	}
	if err := change.KeepSecrets(ctx); err != nil {
		return err
	}
	if outcome.Image == "" {
		return nil // nobody knows what the image has
	}
	return change.SetImageHasCheck(ctx, outcome.ImageHasCheck)
}
