package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/podman"
	"github.com/enzopita/nori/internal/private"
)

// operations are the ones that the server asked of this machine, as link.Apps says.
// Each one has a folder of its own with a record, written before anything that
// depends on it happens. The record is what counts, and not what the process knows:
// the process can stop at any moment, and another agent can have the same folder.
type operations struct {
	directory string
	apps      *podman.Apps
	work      *background.Group

	mu sync.Mutex
	// working has the operations that this process carries out, by ID.
	working map[string]*attempt
}

// attempt is an operation that this process carries out.
type attempt struct {
	news chan struct{} // closed when there is something new to tell
	// cancel stops what the operation does, once its record is cancelled. It is nil until
	// the operation reads its record for the first time.
	cancel context.CancelFunc
	// stopped is closed once the operation has to start nothing else, as podman.Notes says.
	stopped chan struct{}
	// awaits says that the server sends the credential of the registry later. It is false
	// again once the credential came, and then came is closed. The credential is nil if the
	// project has none anymore.
	awaits     bool
	came       chan struct{}
	credential *app.RegistryCredential
	// stuck is why the operation does not go on now, which app.Progress has, or empty. It does
	// not since the time in since, or that is zero.
	stuck string
	since time.Time
}

func (a *attempt) goesOn() { a.stuck, a.since = "", time.Time{} }

// record is what the agent keeps of an operation.
type record struct {
	Order   app.Order `json:"order"`
	Allowed bool      `json:"allowed"` // whether the server let it begin
	// Cancelled says that the operation is never carried out, and only undone. It is
	// written only before a step that replaces what runs, and no such step comes after.
	Cancelled bool         `json:"cancelled,omitempty"`
	Committed bool         `json:"committed,omitempty"` // as podman.Notes says
	Stopped   bool         `json:"stopped,omitempty"`   // as podman.Notes says
	Steps     []app.Step   `json:"steps"`
	Made      podman.Made  `json:"made"`
	Outcome   *app.Outcome `json:"outcome,omitempty"`
	Closed    bool         `json:"closed"` // as link.Apps says
	damaged   error        // why the rest is empty, or nil
}

// forget deletes what only an operation that goes on needs. What the person wrote is there.
func (r *record) forget() { r.Order.Document, r.Made = nil, podman.Made{} }

// far counts what the operation did that it cannot take back, for podman.Reach. It is 0
// until the operation begins to change what the app has or runs. Of two copies of a record,
// the one from before some of that has less.
func (r *record) far() int {
	if !r.Committed && !slices.ContainsFunc(r.Steps, app.Step.Replaces) {
		return 0
	}
	made := []bool{r.Made.Replaced, !r.Made.Began.IsZero(), r.Made.Stays, r.Made.Failure != "", r.Made.Restored, r.Made.Ended}
	if r.Outcome != nil { // after which forget can take the rest
		return len(made) + 2
	}
	far := 1
	for _, did := range made {
		if did {
			far++
		}
	}
	return far
}

// wentOn reports whether the operation did something new since its record was as last. One that
// tries again writes some things down again, which are the same.
func (r *record) wentOn(last record) bool {
	return r.Outcome != nil || len(r.Steps) != len(last.Steps) || !reflect.DeepEqual(r.Made, last.Made)
}

// isOld reports whether the machine shows that an operation did more than its record says.
// The record is then from a backup, and says nothing of what happened since.
func (r *record) isOld() bool {
	if !r.Order.Action.KeepsApp() {
		return false // nobody keeps how far it got
	}
	last, err := podman.ReachOf(r.Order.App.ID)
	if err != nil {
		slog.Error("could not find out whether the record of an operation is from a backup, so it counts as one that is", "operation", r.Order.Operation, "error", err)
		return true
	}
	return last.Operation == r.Order.Operation && last.Far > r.far()
}

const (
	operationsName = "operations"
	recordName     = "record.json"
)

// openOperations returns the operations that the agent with the data in a directory
// kept. None of them goes on before resume or Allow. The unmanaged are the ones of
// podman.Apps.
func openOperations(data string, unmanaged []string, work *background.Group) (*operations, error) {
	o := &operations{directory: filepath.Join(data, operationsName), apps: podman.OpenApps(data, unmanaged), work: work, working: map[string]*attempt{}}
	if _, err := o.Kept(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *operations) folder(id string) string { return filepath.Join(o.directory, id) }

// all returns every record, by the ID of its operation. A damaged one says only that. So the
// server refuses the agent if the operation still counts, until an administrator accepts it,
// and otherwise closes the operation, which replaces the record.
func (o *operations) all() (map[string]*record, error) {
	folders, err := os.ReadDir(o.directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	records := map[string]*record{}
	for _, folder := range folders {
		kept, err := o.find(folder.Name())
		switch {
		case errors.Is(err, errDamaged):
			kept = record{Order: app.Order{Operation: folder.Name()}, damaged: err}
		case errors.Is(err, app.ErrUnknownOperation):
			continue // the agent stopped before it wrote the record
		case err != nil:
			return nil, err
		}
		records[folder.Name()] = &kept
	}
	return records, nil
}

func (o *operations) Kept() (app.Kept, error) {
	records, err := o.all()
	if err != nil {
		return nil, err
	}
	kept := app.Kept{}
	for id, r := range records {
		if r.damaged != nil {
			slog.Error("an operation cannot go on. If the server refuses this agent because of that, an administrator can let it in with nori machine accept", "operation", id, "error", r.damaged)
		}
		if !r.Closed {
			kept[id] = app.KeptOperation{Allowed: r.Allowed && !r.isOld(), Steps: r.Steps}
		}
	}
	return kept, nil
}

// errDamaged means that nobody can read what an operation wrote down. For the server, that is
// an operation without a record.
var errDamaged = fmt.Errorf("%w that it can read", app.ErrUnknownOperation)

// find returns the record of an operation, or app.ErrUnknownOperation, which can be
// errDamaged.
func (o *operations) find(id string) (record, error) {
	if !app.IsID(id) { // it would be part of a path
		return record{}, app.ErrUnknownOperation
	}
	path := filepath.Join(o.folder(id), recordName)
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return record{}, app.ErrUnknownOperation
	}
	if err != nil {
		return record{}, err
	}
	var kept record
	if err := json.Unmarshal(content, &kept); err != nil {
		return record{}, fmt.Errorf("%w: %s is damaged: %w", errDamaged, path, err)
	}
	return kept, nil
}

// findOwn is find for an operation that this process carries out. If the server closed it
// after its record was damaged, the new record has no order, and says nothing of what the
// operation did. It must not go on with that.
func (o *operations) findOwn(id string) (record, error) {
	kept, err := o.find(id)
	if err == nil && kept.Order.Action == "" {
		return record{}, errDamaged
	}
	return kept, err
}

// write replaces the record of an operation, and tells whoever waits for something
// new. The caller holds the lock.
func (o *operations) write(changed record) error {
	id := changed.Order.Operation
	if !app.IsID(id) { // it would be part of a path
		return errWrongID
	}
	content, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	file, err := private.Create(filepath.Join(o.folder(id), recordName))
	if err != nil {
		return err
	}
	if err := file.Replace(content); err != nil {
		return err
	}
	if working, works := o.working[id]; works {
		close(working.news)
		working.news = make(chan struct{})
	}
	return nil
}

// take keeps the other agents with this folder from an operation until the caller
// releases it. The system releases it if the process ends.
func (o *operations) take(id string) (release func() error, err error) {
	folder, err := os.Open(o.folder(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, app.ErrUnknownOperation
	}
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = errors.New("another agent with the same folder is carrying the operation out")
	}
	if err != nil {
		return nil, errors.Join(err, folder.Close())
	}
	return folder.Close, nil
}

func (o *operations) Accept(order app.Order) error {
	if err := check(order); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(order.Operation)
	switch {
	case errors.Is(err, errDamaged):
		return err // it can have begun
	case errors.Is(err, app.ErrUnknownOperation):
		return o.write(record{Order: order})
	case err != nil:
		return err
	case kept.Closed && kept.Outcome == nil:
		return errors.New("the server sent an operation again that it had closed")
	case !kept.Closed && !reflect.DeepEqual(kept.Order, order):
		return errors.New("the server sent another order with the ID of an operation that this machine has")
	default:
		return nil
	}
}

// check returns why an order is not one that this machine carries out. The agent
// trusts nothing that the server says.
func check(order app.Order) error {
	if !app.IsID(order.Operation) || !app.IsID(order.App.Project.ID) {
		return errWrongID
	}
	if order.App.Project.IDRange < 0 || order.App.Project.IDRange > podman.LastIDRange {
		return errors.New("the server sent an order with a range of user IDs that does not exist")
	}
	if err := api.ProjectName(order.App.Project.Name).Check(); err != nil {
		return err
	}
	if !order.Action.Changes() && !order.GivesAgain() && (order.Image != "" && order.Import == "" || order.Stopped) {
		return errors.New("the server sent an order with what only a change of an app uses, or applying it again")
	}
	if order.GivesAgain() != (order.Revision != "") {
		return errors.New("the server sent an order that says which operation made the revision although its action does not need it, or the opposite")
	}
	if order.Revision != "" && !app.IsID(order.Revision) {
		return errors.New("the server sent an order with an ID of a revision that it does not create")
	}
	if order.Action.NeedsNoDrift() != (order.Recorded != nil) {
		return errors.New("the server sent an order that says how the app was recorded although its action does not need it, or the opposite")
	}
	if order.Recorded != nil {
		if err := (app.Recorded{order.App.ID: *order.Recorded}).Check(); err != nil {
			return err
		}
	}
	if (order.Action == app.GoBack || order.Action == app.UpdateImage) && order.Image == "" {
		return errors.New("the server sent an order to go back or to update an image without the version of one")
	}
	if err := checkImport(order); err != nil {
		return err
	}
	runs := (order.Action == app.Run || order.Document != nil && order.Document.Job) && !order.Stopped
	if runs != (order.Run > 0) || order.Run < 0 {
		return errors.New("the server sent an order that does not say clearly whether a job runs")
	}
	if _, err := app.ReadyTime(order.ReadyTimeout); err != nil {
		return fmt.Errorf("the server sent an order with a time to become ready that no app has: %w", err)
	}
	if order.Image != "" && !app.IsExact(order.Image) {
		return errors.New("the server sent an order to keep a version of an image that is not exact")
	}
	hasDocument := order.Action == app.Create || order.Action.Changes() || order.GivesAgain()
	if !hasDocument && (order.Document != nil || len(order.Volumes) > 0) {
		return errors.New("the server sent an order with a configuration that its action does not use")
	}
	if order.Action != app.RemoveProject && (len(order.Apps) > 0 || order.DeleteVolumes) {
		return errors.New("the server sent an order with what only the removal of a project uses")
	}
	if err := checkDependencies(order); err != nil {
		return err
	}
	if order.Action == app.DeleteVolume { // which is about no app
		if !app.IsID(order.Volume) {
			return errWrongID
		}
		return nil
	}
	if order.Action == app.Download { // which is only about images
		return nil
	}
	if order.Action == app.RemoveProject { // which is about all of them
		if slices.ContainsFunc(order.Apps, func(id string) bool { return !app.IsID(id) }) {
			return errWrongID
		}
		return nil
	}
	if !app.IsID(order.App.ID) {
		return errWrongID
	}
	if err := api.AppName(order.App.Name).Check(); err != nil {
		return err
	}
	if order.Action == app.Run && hasDocument && !order.Document.Job {
		return errors.New("the server sent an order to run an app that is not a job")
	}
	if !hasDocument {
		switch order.Action {
		case app.Start, app.Stop, app.Restart, app.Run, app.Remove:
			return nil
		default:
			return errors.New("the server sent an order for an action that this agent does not know")
		}
	}
	if order.Document == nil {
		return errors.New("the server sent an order to create, change or apply an app without its configuration")
	}
	if slices.ContainsFunc(order.Document.Ports, func(p app.Port) bool { return p.Machine == 0 }) {
		return errors.New("the server sent an order with a port that it did not choose")
	}
	return errors.Join(order.Document.Check(), order.CheckVolumes())
}

// checkImport returns why what an order says of an import cannot be, if it cannot.
func checkImport(order app.Order) error {
	switch {
	case order.Import != "" && (order.Action != app.Create && order.Action != app.Download || !app.IsID(order.Import)),
		order.Import == "" && order.Action == app.Download,
		order.Import != "" && (order.Action == app.Create) != (order.Image != ""):
		return errors.New("the server sent an order that does not say clearly whether it is one of an import")
	case (order.Action == app.Download) != (len(order.Images) > 0):
		return errors.New("the server sent an order that does not say clearly which images it downloads")
	}
	for _, image := range order.Images {
		if full, err := app.FullImage(image); err != nil || full != image {
			return errors.New("the server sent an order for an image without its complete name")
		}
	}
	return nil
}

var errWrongID = errors.New("the server sent an order with an ID that it does not create")

// checkDependencies returns why the apps for which an order waits are not ones that this
// machine can wait for.
func checkDependencies(order app.Order) error {
	starts := order.Action == app.Start || order.Action == app.Restart || order.Action == app.Run
	if len(order.Dependencies) > 0 && order.Document == nil && !starts {
		return errors.New("the server sent an order that waits for other apps with an action that starts none")
	}
	named := make([]app.Dependency, 0, len(order.Dependencies))
	for _, d := range order.Dependencies {
		if !app.IsID(d.ID) || d.Operation != "" && !app.IsID(d.Operation) {
			return errors.New("the server sent an order that waits for an app with an ID that it does not create")
		}
		if d.ID == order.App.ID {
			return errors.New("the server sent an order for an app that waits for itself")
		}
		if err := errors.Join(api.AppName(d.Name).Check(), d.Until.Check()); err != nil {
			return err
		}
		if d.Run < 0 || (d.Run > 0 || d.EndedWell) && d.Until != app.UntilEndedWell {
			return errors.New("the server sent an order that waits for an app as if it was a job, or for a job that ran a number of times that cannot be")
		}
		if _, err := app.ReadyTime(d.ReadyTimeout); err != nil {
			return fmt.Errorf("the server sent an order that waits for an app with a time to become ready that no app has: %w", err)
		}
		named = append(named, app.Dependency{App: d.Name, Until: d.Until})
	}
	if order.Document != nil && !slices.Equal(named, order.Document.Dependencies) {
		return errors.New("the server sent an order that waits for other apps than its configuration")
	}
	return nil
}

// resume goes on, while the server is away, with the operations that had stopped the
// container of an app when the agent ended: the app comes back only once they end, and it
// does not depend on the server (ADR 0003). It does the same with the ones whose job
// began, because the machine forgets how the job ended when it starts again. They have all
// that they need on the machine.
//
// The others wait for Allow. So does one whose app someone changed since, and one that is not
// the last one of its app, or that did more than its record says, as the machine shows: the
// agent can be from a backup, and the server can have ended the operation long ago.
func (o *operations) resume(ctx context.Context) {
	records, err := o.all()
	if err != nil {
		slog.Error("could not find out which operations had stopped an app", "error", err)
	}
	for id, kept := range records {
		if o.carriesOut(id) {
			continue
		}
		action := kept.Order.Action
		replaces := action.Changes() || action == app.Restart || action.AlwaysGivesAgain()
		stopped := replaces && slices.Contains(kept.Steps, app.Stopping)
		jobBegan := kept.Order.Run != 0 && !kept.Made.Began.IsZero()
		if !kept.Allowed || kept.Closed || kept.Outcome != nil || !stopped && !jobBegan {
			continue
		}
		last, err := podman.ReachOf(kept.Order.App.ID)
		goesOn := last.Operation == id && last.Far <= kept.far()
		if err == nil && goesOn {
			goesOn, err = podman.LeftBy(ctx, kept.Order, kept.Made)
		}
		if err == nil && goesOn {
			slog.Info("going on with an operation that had stopped an app or started a job", "operation", id, "app", kept.Order.App.FullName())
			err = o.Allow(id, app.Confidential{})
		}
		if err != nil {
			slog.Error("could not go on with an operation before the server asks for it", "operation", id, "error", err)
		}
	}
}

// carriesOut reports whether this process carries an operation out.
func (o *operations) carriesOut(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, works := o.working[id]
	return works
}

// checkConfidential does what check does, for what is confidential. The error has no
// part of it.
func checkConfidential(confidential app.Confidential) error {
	credentials := slices.Collect(maps.Values(confidential.Registries))
	if confidential.Registry != nil {
		credentials = append(credentials, *confidential.Registry)
	}
	for _, credential := range credentials {
		if err := errors.Join(api.RegistryUser(credential.User).Check(), api.CheckRegistryPassword(credential.Password)); err != nil {
			return fmt.Errorf("the server sent a credential that no registry has: %w", err)
		}
	}
	for _, value := range confidential.Secrets {
		if err := app.CheckSecret(value); err != nil {
			return fmt.Errorf("the server sent a secret that no project has: %w", err)
		}
	}
	return nil
}

// Allow begins an operation, or goes on with it. What is confidential stays in memory,
// and only while the operation needs it. The server sends it again each time, and what the
// operation waits for as soon as the server has seen that. The record has none of it, except
// for what is in a unit of the app, such as a secret in a command: it has the units until the
// operation is closed.
func (o *operations) Allow(id string, confidential app.Confidential) error {
	if err := checkConfidential(confidential); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if working, works := o.working[id]; works {
		if working.awaits && !confidential.RegistryLater {
			working.awaits, working.credential = false, confidential.Registry
			close(working.came)
		}
		return nil
	}
	if _, err := o.find(id); err != nil {
		return err
	}
	release, err := o.take(id)
	if err != nil {
		return err
	}
	begins, err := o.begin(id, confidential, release)
	if !begins {
		err = errors.Join(err, release())
	}
	return err
}

// begin carries an operation out at the same time as the rest, if there is still
// something to do. It releases the operation after that. The caller holds the lock.
func (o *operations) begin(id string, confidential app.Confidential, release func() error) (begins bool, err error) {
	// Another agent could change the record until this one took the operation.
	kept, err := o.find(id)
	switch {
	case err != nil:
		return false, err
	case kept.Outcome != nil:
		return false, nil
	case kept.Closed, kept.isOld():
		return false, app.ErrUnknownOperation
	}
	if !kept.Allowed {
		kept.Allowed = true
		if err := o.write(kept); err != nil {
			return false, err
		}
	}
	err = o.work.Go(func(ctx context.Context) {
		o.finish(ctx, kept.Order, confidential)
		o.mu.Lock()
		defer o.mu.Unlock()
		close(o.working[id].news)
		delete(o.working, id)
		if err := release(); err != nil {
			slog.Error("could not release an operation", "operation", id, "error", err)
		}
	})
	if err != nil {
		return false, err
	}
	o.working[id] = &attempt{
		news: make(chan struct{}), stopped: make(chan struct{}),
		awaits: confidential.RegistryLater, came: make(chan struct{}),
	}
	if kept.Stopped {
		close(o.working[id].stopped)
	}
	return true, nil
}

func (o *operations) Cancel(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(id)
	if err != nil {
		return err
	}
	tooLate := kept.Committed || slices.ContainsFunc(kept.Steps, app.Step.Replaces)
	switch {
	case tooLate && kept.Order.Action == app.Run, // which does nothing else
		kept.Order.Import != "" && kept.Order.Action == app.Create: // whose app is created anyway
		return o.startNothingElse(kept)
	case tooLate || kept.Outcome != nil || kept.Cancelled:
		return nil
	case kept.Closed:
		return app.ErrUnknownOperation
	}
	kept.Cancelled = true
	return o.interrupt(kept, func(working *attempt) {
		if working.cancel != nil {
			working.cancel()
		}
	})
}

func (o *operations) StopJob(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(id)
	if err != nil || kept.Order.Run == 0 {
		return err
	}
	return o.startNothingElse(kept)
}

// startNothingElse makes the job of an operation that did not end be stopped, or never
// started. In an import, that goes for any app that did not start yet. The caller holds
// the lock.
func (o *operations) startNothingElse(kept record) error {
	if kept.Closed || kept.Outcome != nil || kept.Stopped {
		return nil
	}
	kept.Stopped = true
	return o.interrupt(kept, func(working *attempt) { close(working.stopped) })
}

// interrupt writes what a person asked of an operation that did not end, and tells it to
// whatever carries the operation out in this process. The caller holds the lock.
func (o *operations) interrupt(asked record, tell func(*attempt)) error {
	id := asked.Order.Operation
	working, works := o.working[id]
	if !works {
		release, err := o.take(id)
		if err != nil {
			return err
		}
		defer release() //nolint:errcheck // nothing was written to the folder that it closes
	}
	if err := o.write(asked); err != nil {
		return err
	}
	if works {
		tell(working)
	}
	return nil
}

// finish carries an order out until it ends or is cancelled, and keeps how it ends. If
// the agent stops first, the operation goes on when the server allows it again, or before
// that as resume says.
func (o *operations) finish(ctx context.Context, order app.Order, confidential app.Confidential) {
	defer memory.GiveBackSoon() // an order can have megabytes
	var outcome app.Outcome
	ended := insist(ctx, order.Operation, func() (err error) {
		outcome, err = o.carryOutOrUndo(ctx, order, confidential)
		return err
	})
	if ended {
		// Without its result, the operation would be carried out again.
		insist(ctx, order.Operation, func() error {
			return o.update(order.Operation, func(r *record) {
				r.Outcome = &outcome
				if r.Closed {
					r.forget()
				}
			})
		})
		if err := o.apps.DeleteUnusedImages(ctx, o.unfinished); err != nil && ctx.Err() == nil {
			slog.Error("could not delete the images that nothing needs anymore", "error", err)
		}
	}
}

// unfinished returns what each operation that did not end made until now. A closed one
// did not end while this process carries it out.
func (o *operations) unfinished() ([]podman.Made, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.all()
	if err != nil {
		return nil, err
	}
	var made []podman.Made
	for id, r := range records {
		if _, works := o.working[id]; r.Outcome == nil && (works || !r.Closed) {
			made = append(made, r.Made)
		}
	}
	return made, nil
}

// insistWait is how long an operation waits after something kept it from going on.
const insistWait = 5 * time.Second

// insist calls do until it works, and reports whether it did before the agent stopped. It
// gives up on an operation without a record, which nothing brings back. The log has each
// failure once, for as long as it is the same one.
func insist(ctx context.Context, id string, do func() error) bool {
	for before := ""; ; {
		err := do()
		if err == nil {
			return true
		}
		if errors.Is(err, app.ErrUnknownOperation) {
			slog.Error("an operation cannot go on", "operation", id, "error", err)
			return false
		}
		if now := err.Error(); now != before {
			slog.Warn("an operation was interrupted", "operation", id, "error", err)
			before = now
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(insistWait):
		}
	}
}

// carryOutOrUndo carries an order out, unless its record says that it was cancelled, or
// says so before the end. Then it makes the machine be as it was before the operation,
// which did not begin to replace what runs.
func (o *operations) carryOutOrUndo(ctx context.Context, order app.Order, confidential app.Confidential) (app.Outcome, error) {
	untilCancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelled, err := o.heed(order.Operation, cancel)
	if err != nil {
		return app.Outcome{}, err
	}
	if !cancelled {
		written := notes{o, order.Operation}
		outcome, err := o.apps.CarryOut(untilCancelled, order, confidential, written)
		kept, readErr := written.read()
		switch {
		case readErr != nil:
			return app.Outcome{}, errors.Join(err, readErr)
		case kept.Cancelled: // which also interrupted what the operation did
			if err != nil { // otherwise, it ended just before that
				slog.Info("an operation was cancelled before it ended", "operation", order.Operation, "error", err)
			}
		case err != nil:
			return app.Outcome{}, err
		default:
			return outcome, nil
		}
	}
	if err := o.apps.Undo(ctx, order); err != nil {
		return app.Outcome{}, err
	}
	return app.Outcome{Result: app.Cancelled}, nil
}

// heed makes whoever cancels an operation that this process carries out call cancel from
// now on. It reports whether someone cancelled it before.
func (o *operations) heed(id string, cancel context.CancelFunc) (cancelled bool, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.findOwn(id)
	if err != nil {
		return false, err
	}
	o.working[id].cancel = cancel
	return kept.Cancelled, nil
}

// errCancelled means that an operation cannot go on, because it was cancelled.
var errCancelled = errors.New("the operation was cancelled")

// goOn changes the record of an operation that this process carries out, before the
// operation does what the change says. Of a cancellation and a change after which it is
// too late for one, whichever is written first keeps the other one from happening.
func (o *operations) goOn(id string, change func(*record)) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.findOwn(id)
	if err != nil {
		return err
	}
	if kept.Cancelled {
		return errCancelled
	}
	return o.change(kept, change)
}

// update changes the record of an operation that this process carries out.
func (o *operations) update(id string, do func(*record)) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.findOwn(id)
	if err != nil {
		return err
	}
	return o.change(kept, do)
}

// change changes a record, and then what the machine shows of the operation. This order
// matters: if something stops the agent between both, the record says more than the machine,
// and not less. The caller holds the lock.
func (o *operations) change(kept record, do func(*record)) error {
	last, before := kept, kept.far()
	do(&kept)
	far := kept.far()
	if err := o.write(kept); err != nil {
		return err
	}
	if working, works := o.working[kept.Order.Operation]; works && kept.wentOn(last) {
		working.goesOn()
	}
	if far == before || !kept.Order.Action.KeepsApp() {
		return nil
	}
	return podman.KeepReach(kept.Order.App.ID, podman.Reach{Operation: kept.Order.Operation, Far: far})
}

// progressWait is how long Progress waits for something new. The server gives an
// answer a little longer.
const progressWait = 3 * time.Second

func (o *operations) Progress(ctx context.Context, id string, seen int) (app.Progress, error) {
	ctx, cancel := context.WithTimeout(ctx, progressWait)
	defer cancel()
	for {
		kept, stuck, news, err := o.findWithNews(id)
		if err != nil {
			return app.Progress{}, err
		}
		if kept.Closed && kept.Outcome == nil {
			return app.Progress{}, app.ErrUnknownOperation
		}
		if len(kept.Steps) > seen || kept.Outcome != nil || ctx.Err() != nil {
			return app.Progress{Steps: kept.Steps, Stuck: stuck, Outcome: kept.Outcome}, nil
		}
		select {
		case <-news:
		case <-ctx.Done():
		}
	}
}

// findWithNews returns the record of an operation, why it does not go on now, if it does not,
// and what is closed once the record is another one. The last two say nothing if this process
// does not carry the operation out.
func (o *operations) findWithNews(id string) (kept record, stuck string, news <-chan struct{}, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if kept, err = o.find(id); err != nil {
		return record{}, "", nil, err
	}
	if working, works := o.working[id]; works {
		stuck, news = working.stuck, working.news
	}
	return kept, stuck, news, nil
}

func (o *operations) Close(id string) error {
	if !app.IsID(id) {
		return app.ErrUnknownOperation
	}
	defer memory.GiveBackSoon() // the record still has the whole order
	o.mu.Lock()
	defer o.mu.Unlock()
	_, works := o.working[id]
	if !works {
		release, err := o.take(id)
		if err != nil && !errors.Is(err, app.ErrUnknownOperation) {
			return err
		}
		if err == nil {
			defer release() //nolint:errcheck // nothing was written to the folder that it closes
		}
	}
	kept, err := o.find(id)
	if errors.Is(err, app.ErrUnknownOperation) {
		kept, err = record{Order: app.Order{Operation: id}}, nil // so that a late copy of the order is refused
	}
	if err != nil || kept.Closed {
		return err
	}
	kept.Closed = true
	// The server can close an operation that still goes on, if it is from a backup and does
	// not know it. To give the app back what it had, the operation needs what it kept.
	if !works || kept.Outcome != nil {
		kept.forget()
	}
	// An agent that something killed while it wrote the record left a part of it. If this
	// fails, the operation is not closed yet, so the server asks again.
	if err := private.RemoveUnfinished(filepath.Join(o.folder(id), recordName)); err != nil {
		return err
	}
	if err := o.write(kept); err != nil {
		return err
	}
	return o.forgetOld()
}

// closedTime is how long the record of a closed operation stays. No copy of an order
// is that late.
const closedTime = 30 * 24 * time.Hour

// forgetOld deletes the records of the operations that were closed long ago.
func (o *operations) forgetOld() error {
	records, err := o.all()
	if err != nil {
		return err
	}
	for id, r := range records {
		if !r.Closed {
			continue
		}
		info, err := os.Stat(filepath.Join(o.folder(id), recordName))
		if err != nil {
			return err
		}
		if time.Since(info.ModTime()) < closedTime {
			continue
		}
		if err := os.RemoveAll(o.folder(id)); err != nil {
			return err
		}
	}
	return nil
}

func (o *operations) UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error) {
	return podman.UsedPorts(ctx, ports)
}

func (o *operations) States(ctx context.Context, recorded app.Recorded) (app.Statuses, error) {
	if err := recorded.Check(); err != nil {
		return nil, err
	}
	return podman.States(ctx, recorded)
}

// notes are where an operation that this process carries out writes down how far it
// is.
type notes struct {
	operations *operations
	operation  string
}

func (n notes) read() (record, error) {
	n.operations.mu.Lock()
	defer n.operations.mu.Unlock()
	return n.operations.findOwn(n.operation)
}

func (n notes) Begin(step app.Step) error {
	kept, err := n.read()
	if err != nil {
		return err
	}
	if slices.Contains(kept.Steps, step) {
		return nil
	}
	return n.operations.goOn(n.operation, func(r *record) { r.Steps = append(r.Steps, step) })
}

func (n notes) Commit() error {
	return n.operations.goOn(n.operation, func(r *record) { r.Committed = true })
}

func (n notes) Start(boot string) error {
	stopped := false
	err := n.operations.goOn(n.operation, func(r *record) {
		if !r.Made.Began.IsZero() {
			return
		}
		if stopped = r.Stopped; stopped {
			return
		}
		if !slices.Contains(r.Steps, app.Starting) {
			r.Steps = append(r.Steps, app.Starting)
		}
		r.Made.Began, r.Made.Boot = time.Now(), boot
	})
	if err == nil && stopped {
		return podman.ErrNeverStarted
	}
	return err
}

func (n notes) Stuck(reason string) time.Time {
	n.operations.mu.Lock()
	defer n.operations.mu.Unlock()
	working := n.operations.working[n.operation]
	if working.since.IsZero() {
		working.since = time.Now()
	}
	working.stuck = reason
	return working.since
}

func (n notes) GoesOn() {
	n.operations.mu.Lock()
	defer n.operations.mu.Unlock()
	n.operations.working[n.operation].goesOn()
}

func (n notes) Stopped() <-chan struct{} {
	n.operations.mu.Lock()
	defer n.operations.mu.Unlock()
	return n.operations.working[n.operation].stopped
}

func (n notes) Credential(ctx context.Context) (*app.RegistryCredential, error) {
	n.operations.mu.Lock()
	working := n.operations.working[n.operation]
	n.operations.mu.Unlock()
	select {
	case <-working.came:
		return working.credential, nil // which nothing changes anymore
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n notes) Made() (podman.Made, error) {
	kept, err := n.read()
	return kept.Made, err
}

func (n notes) Keep(change func(*podman.Made)) error {
	return n.operations.update(n.operation, func(r *record) { change(&r.Made) })
}

func (n notes) Others() (map[string][]app.Step, error) {
	records, err := n.operations.all()
	if err != nil {
		return nil, err
	}
	others := map[string][]app.Step{}
	for id, r := range records {
		if id != n.operation && r.Allowed && !r.Closed && r.Outcome == nil && !r.Order.Stopped {
			others[r.Order.App.ID] = r.Steps
		}
	}
	return others, nil
}

func (n notes) LastRun(job string, after int64) (*app.Outcome, error) {
	records, err := n.operations.all()
	if err != nil {
		return nil, err
	}
	var last *app.Outcome
	for _, r := range records {
		// Until the job began, the operation applied nothing, or only created the job.
		if r.Order.App.ID == job && r.Order.Run > after && r.Outcome != nil && r.Outcome.Applied && slices.ContainsFunc(r.Steps, app.Step.Replaces) {
			last, after = r.Outcome, r.Order.Run
		}
	}
	return last, nil
}

func (n notes) Arrived(operation string) (bool, error) {
	kept, err := n.operations.find(operation)
	if errors.Is(err, app.ErrUnknownOperation) {
		return false, nil
	}
	return kept.Allowed || kept.Closed, err
}
