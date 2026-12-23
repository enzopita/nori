package podman

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// Apps creates and changes the apps of this machine.
type Apps struct {
	// Unmanaged are the IDs of the apps and of the volumes that were on the machine when it
	// joined its server, as Existing returns them. They are of a server that it had before,
	// or of this one, which forgot the machine. Nori does not change them, even if their
	// project still exists.
	Unmanaged []string

	// reserving is held from the check that something is free until it is taken.
	reserving sync.Mutex
	images    images
	downloads downloads
}

// OpenApps returns the apps of this machine, for the only agent that has the data in a
// directory.
func OpenApps(data string) *Apps {
	return &Apps{
		images:    images{path: filepath.Join(data, "images.json")},
		downloads: downloads{path: filepath.Join(data, "downloads.json")},
	}
}

// Times of an app. The tests build a nori of their own with shorter ones, as the
// flag -X of the linker allows. Nothing changes them in a nori that was built.
var (
	// readyTime is how long an app without a health check has to run in a row to be
	// ready.
	readyTime = "10s"
	// startLimit is how long one start of the container can take. The first one copies the
	// files of the image for the user IDs of the project, which takes minutes for a large
	// image on a slow disk.
	startLimit = "15m"
	// readyLimit is how long an app has to become ready, since the end of its first start,
	// if its document does not say it.
	readyLimit = "2m"
	// stableTime is how long an app has to run in a row for its failures to be
	// forgotten.
	stableTime = "10m"
)

// checkInterval is how often Nori looks at an app that has to become ready.
const checkInterval = 500 * time.Millisecond

// Journal is where an operation writes down how far it is, before it goes on. If Nori
// stops in the middle, the operation goes on from there when it begins again.
type Journal interface {
	// Begin writes down that a step begins. It does nothing if the step began before. If
	// someone cancelled the operation, it fails, and the step must not happen.
	Begin(step app.Step) error
	// Commit does what Begin does for a step that replaces what runs, for an operation
	// that changes an app without any such step: from here on, it is too late to cancel.
	Commit() error
	// Start does what Begin does for the step in which the operation starts the container
	// that it gives the app, and writes Made.Began and Made.Boot down with it. If the
	// operation has to start nothing else, it fails with ErrNeverStarted, and the container
	// must not start. It does nothing if the operation did that before.
	Start(boot string) error
	// Stopped is closed once someone stops the job that the operation runs, or cancels the
	// import that it is a part of, so that it has to start nothing else.
	Stopped() <-chan struct{}
	// Made returns what the operation did until now that its steps do not say.
	Made() (Made, error)
	// Keep changes what Made returns.
	Keep(change func(*Made)) error
	// Others returns the steps that the other operations of this machine began, by the ID
	// of their app. It has the ones that did not end and that can start their app.
	Others() (map[string][]app.Step, error)
	// LastRun returns the outcome of the last operation of this machine that ran the job
	// with an ID and ended, among the ones after a number. It is nil if there is none.
	LastRun(job string, after int64) (*app.Outcome, error)
	// Arrived reports whether another operation began on this machine, or ended without
	// that.
	Arrived(operation string) (bool, error)
}

// Made is what an operation has to remember to go on after an interruption, besides
// its steps.
type Made struct {
	// Checked says that the app was as the server recorded it when the operation began.
	Checked bool `json:"checked,omitempty"`
	// Image is the exact version of the image that the operation gives to the app. It
	// is empty until all that the container needs is ready. ImageID is the ID that Podman
	// gives to it, from when the machine has it.
	Image   string `json:"image,omitempty"`
	ImageID string `json:"image_id,omitempty"`
	// DataFolders are the ones of app.Outcome.
	DataFolders []string `json:"data_folders,omitempty"`
	// ImageHasCheck says whether that image has a health check.
	ImageHasCheck bool `json:"image_has_check,omitempty"`
	// Unmet is why an app of an import is created without being started, or empty.
	Unmet string `json:"unmet,omitempty"`
	// Unit is the one that the app had before a change, and Next is the one that the
	// operation gives it. They stay here only until the operation is closed. The secrets of
	// the order are not here, so an interrupted operation could not write Next again.
	Unit string `json:"unit,omitempty"`
	Next string `json:"next,omitempty"`
	// CanStart says that Podman could do what a start, a restart or a run needs, before the
	// operation changed anything. From then on, it goes on without another check, and without
	// waiting for other apps.
	CanStart bool `json:"can_start,omitempty"`
	// Replaced says that the operation stopped the container from before for good.
	Replaced bool `json:"replaced,omitempty"`
	// Stays says that the app keeps what the operation gave it: it became ready with that, or
	// nothing had to run. The operation writes this down before it deletes what the app had
	// before. From then on, it neither judges the app again nor goes back.
	Stays bool `json:"stays,omitempty"`
	// Failure is why a change goes back, or why a job did not end well. It is empty if
	// that is not so.
	Failure string `json:"failure,omitempty"`
	// Restored says that the app has its unit from before a change again, and that the change
	// stopped its own container for good.
	Restored bool `json:"restored,omitempty"`
	// Began is right before the operation asked systemd to start the container for the first
	// time, and Boot is the ID that Linux gave to that start of the machine. Nothing starts a
	// job again from then on.
	Began time.Time `json:"began,omitzero"`
	Boot  string    `json:"boot,omitempty"`
	// Tried is when the first attempt to start the container of an app that is not a job
	// ended, or when Nori did not wait for that any longer. TriedAgain is the same for the one
	// that a change goes back to. From then on, systemd starts it again if it ends. The time
	// that the app has to become ready counts from there, however often the operation is
	// interrupted. If an interruption leaves nobody who knows when the attempt ended, Tried is
	// when it began.
	Tried      time.Time `json:"tried,omitzero"`
	TriedAgain time.Time `json:"tried_again,omitzero"`
	// Ended says that the job ended, whether well or not, and Stopped that this was
	// because someone stopped it.
	Ended   bool `json:"ended,omitempty"`
	Stopped bool `json:"stopped,omitempty"`
	// Doomed are the names of the volumes that the operation began to delete, after it found
	// out that it can. Podman forgets a volume before it deletes its files.
	Doomed []string `json:"doomed,omitempty"`
}

// ErrNeverStarted means that someone stopped a job, or cancelled the import that an app is
// a part of, before its container started.
var ErrNeverStarted = errors.New("someone stopped it before it began")

// ErrInterrupted means that Nori or the machine is stopping, so that nobody knows how
// an operation would have ended.
var ErrInterrupted = errors.New("nori or the machine is stopping")

// CarryOut does what an order says, which was checked. It fails only if something
// interrupted it. Doing the same order again then goes on from what the journal says,
// or from the beginning if that changes nothing. It leaves nothing of what is
// confidential, which the order needs only to begin.
func (a *Apps) CarryOut(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	if order.Recorded != nil {
		if err := checkRecorded(ctx, order, journal); err != nil {
			return outcomeOf(ctx, false, err)
		}
	}
	outcome, err := a.carryOut(ctx, order, confidential, journal)
	if err != nil || !order.Action.KeepsApp() || !outcome.Applied && order.Recorded == nil {
		return outcome, err
	}
	made, err := journal.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	// What runs after a change that could not go back can be the container of the change.
	if outcome.Applied || made.Failure == "" || made.Restored {
		keepContainer(ctx, order.App.ID)
	}
	kept, err := readWritten(order.App.ID)
	if err != nil {
		return app.Outcome{}, err
	}
	// Without having been applied, the operation changed at most whether the app starts with
	// the machine. Any other unit is one that it could not take back. The server must not
	// record that one, so that the app shows what is different. But a job whose run someone
	// cancelled before it began keeps the unit that the run gave it.
	if outcome.Applied || outcome.Result == app.Cancelled || kept.Unit.Digest == order.Recorded.Digest {
		outcome.Unit = &kept.Unit
	}
	return outcome, nil
}

// checkRecorded fails if the app of an order is not as the server recorded it, before
// the order changes anything. The server looked too, but someone can change the app
// between both.
func checkRecorded(ctx context.Context, order app.Order, journal Journal) error {
	made, err := journal.Made()
	if err != nil || made.Checked {
		return err
	}
	if err := refuseDrift(ctx, order); err != nil {
		return err
	}
	id := order.App.ID
	// So the unit is the one that Nori wrote, also if what the machine kept of it is not,
	// because someone restored only a part of the machine.
	unit, err := readUnit(id)
	if err != nil {
		return err
	}
	kept, err := readWritten(id)
	if err != nil {
		return err
	}
	if kept.Unit != unitOf(unit) {
		if err := keepWritten(id, unit); err != nil {
			return err
		}
	}
	return journal.Keep(func(m *Made) { m.Checked = true })
}

// refuseDrift fails if the app of an order is not as the server recorded it at this
// moment. It also fails if nobody can tell that of its container, because the order would
// replace it, and with it what someone changed.
func refuseDrift(ctx context.Context, order app.Order) error {
	id := order.App.ID
	now, err := look(ctx, id)
	if err != nil {
		return err
	}
	recorded, seen := app.Recorded{id: *order.Recorded}, map[string]appearance{id: now}
	var containers map[string]app.Drift
	unchecked := inCheckLimit(ctx, func(ctx context.Context) (err error) {
		containers, err = compareContainers(ctx, recorded, seen)
		return err
	})
	drift, err := findDrift(ctx, recorded, seen, containers)
	if err != nil {
		return err
	}
	if len(drift) > 0 {
		return app.DriftError{Drift: drift[id]}
	}
	// To start an app that runs replaces nothing, and an app has to stop whenever someone
	// wants that.
	if (order.Action == app.Start || order.Action == app.Stop) && !interrupted(ctx) {
		return nil
	}
	return unchecked
}

func (a *Apps) carryOut(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	switch order.Action {
	case app.Create:
		return a.create(ctx, order, confidential, journal)
	case app.Change, app.GoBack, app.UpdateImage:
		return a.change(ctx, order, confidential, journal)
	case app.Start:
		applied, err := start(ctx, order, journal)
		return outcomeOf(ctx, applied, err)
	case app.Stop:
		applied, err := stop(ctx, order.App.ID, journal)
		return outcomeOf(ctx, applied, err)
	case app.Restart:
		applied, err := restart(ctx, order, journal)
		return outcomeOf(ctx, applied, err)
	case app.Run:
		applied, err := a.runAgain(ctx, order, confidential, journal)
		if errors.Is(err, errJobStopped) || errors.Is(err, ErrNeverStarted) {
			return app.Outcome{Result: app.Cancelled, Applied: applied}, nil
		}
		return outcomeOf(ctx, applied, err)
	case app.Download:
		return a.downloadAll(ctx, order, confidential.Registries, journal)
	case app.Apply, app.ReplaceSecret:
		return a.apply(ctx, order, confidential, journal)
	case app.Remove:
		applied, err := a.remove(ctx, order.App, journal)
		return outcomeOf(ctx, applied, err)
	case app.DeleteVolume:
		applied, err := deleteVolume(ctx, order, journal)
		return outcomeOf(ctx, applied, err)
	case app.RemoveProject:
		applied, err := a.removeProject(ctx, order, journal)
		return outcomeOf(ctx, applied, err)
	default:
		return outcomeOf(ctx, false, errors.New("the machine does not know the action of the operation"))
	}
}

// Undo makes the machine be as it was before an order that was cancelled, which began
// no step that replaces what runs. It can run again after an interruption.
func (a *Apps) Undo(ctx context.Context, order app.Order) error {
	if order.GivesAgain() { // also if it runs a job
		return clearAgain(ctx, order)
	}
	switch order.Action {
	case app.Create:
		return a.clear(ctx, order)
	case app.Change, app.GoBack, app.UpdateImage:
		return clearChange(ctx, order)
	case app.Start, app.Stop, app.Restart, app.Run, app.Remove, app.DeleteVolume, app.RemoveProject, app.Download:
		return nil // they change nothing before a step that is too late to cancel
	default:
		return errors.New("the machine does not know the action of the operation")
	}
}

// outcomeOf is how an action ended that either failed for a reason or worked, unless
// something interrupted it.
func outcomeOf(ctx context.Context, applied bool, err error) (app.Outcome, error) {
	if err == nil {
		return app.Outcome{Result: app.Succeeded, Applied: true}, nil
	}
	if interrupted(ctx) {
		return app.Outcome{}, ErrInterrupted
	}
	return app.Outcome{Result: app.Failed, Reason: app.Printable(reasonOf(ctx, err)), Applied: applied}, nil
}

// interrupted reports whether Nori or the machine is stopping. systemd stops the apps
// at the same time as Nori, so an app can end before Nori hears that it has to.
func interrupted(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	state, err := systemd.Control(ctx, "show", "--property=SystemState", "--value")
	if err != nil {
		slog.Error("could not find out whether the machine is stopping", "error", err)
	}
	return state == "stopping" || ctx.Err() != nil
}

// create creates an app, and waits until it is ready, or until it ends if it is a job.
//
// Until the app exists, a failure leaves nothing of it. The app exists from just
// before its container starts for the first time: if it does not become ready then, it
// stays stopped, also when the machine starts again. In an import, it also exists without
// having started, if Made.Unmet says why.
func (a *Apps) create(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (app.Outcome, error) {
	made, err := journal.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if made.Image == "" {
		if err := a.prepare(ctx, order, confidential, journal); err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			a.letGoImage(order)
			return outcomeOf(ctx, false, withCleanup(err, a.clear(ctx, order)))
		}
		if made, err = journal.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	a.letGoImage(order)
	if made.Unmet != "" {
		return createdOnly(made, made.Unmet), nil
	}
	if order.Document.Job {
		err = runJob(ctx, order.App.ID, journal)
	} else {
		err = startUnit(ctx, order.App.ID, order.Document.ReadyTimeout, journal)
		if err == nil {
			_, err = startWithMachine(ctx, order.App.ID, true)
		}
	}
	if order.Import != "" && errors.Is(err, ErrNeverStarted) {
		return createdOnly(made, errImportCancelled.Error()), nil
	}
	outcome, interruption := outcomeOf(ctx, true, err)
	if interruption != nil {
		return app.Outcome{}, interruption
	}
	outcome.Image, outcome.DataFolders, outcome.ImageHasCheck = made.Image, made.DataFolders, made.ImageHasCheck
	if err != nil && !order.Document.Job {
		if err := stopUnit(ctx, order.App.ID); err != nil {
			slog.Error("could not stop an app that did not become ready", "app", order.App.ID, "error", err)
		}
	}
	return outcome, nil
}

// createdOnly is how the creation of an app ended that did not start it, for a reason.
func createdOnly(made Made, why string) app.Outcome {
	return app.Outcome{
		Result: app.Failed, Reason: app.Printable(why), Applied: true,
		Image: made.Image, DataFolders: made.DataFolders, ImageHasCheck: made.ImageHasCheck,
	}
}

// prepare does all that comes before the container. It can run again after an
// interruption. If it fails, what is left goes with clear, except for the settings that
// all apps share. DeleteUnusedImages deletes the image.
func (a *Apps) prepare(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) error {
	prepared, err := a.obtain(ctx, order, confidential, journal)
	if err != nil {
		return err
	}
	content, err := prepared.unit()
	if err != nil {
		return err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if prepared.unmet == "" { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, order.App.ID, order.Document.Ports); err != nil {
			return err
		}
	}
	if err := reserve(ctx, order.App, false); err != nil {
		return err
	}
	if err := writeUnit(ctx, order.App.ID, content); err != nil {
		return err
	}
	return journal.Keep(prepared.keepIn)
}

// errNoNewerImage means that the app of an order to update its image has the newest one.
var errNoNewerImage = errors.New("the app has the newest version of its image")

// obtain gets the image of an order, waits for the apps that it depends on, and gives
// Podman what the unit of the app needs besides the image. It changes nothing that runs,
// and can run again after an interruption. If it fails, what is left are the image, and
// the config files, secrets and volumes of the operation.
func (a *Apps) obtain(ctx context.Context, order app.Order, confidential app.Confidential, journal Journal) (configuration, error) {
	variables, err := deliver(order, confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	secretFiles, err := deliverFiles(order, confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	var check []app.Hidden
	if order.Document.HealthCheck != nil {
		if check, err = order.Document.HealthCheck.Command(confidential.Secrets); err != nil {
			return configuration{}, err
		}
	}
	if err := checkLimits(ctx, *order.Document); err != nil {
		return configuration{}, err
	}
	got, err := a.imageFor(ctx, order, confidential.Registry, journal)
	if err != nil {
		return configuration{}, err
	}
	if order.Action == app.UpdateImage && isSame(ctx, got, order.Image) {
		return configuration{}, errNoNewerImage
	}
	arguments, err := order.Document.Arguments(got.program, confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	files, err := writeFiles(order)
	if err != nil {
		return configuration{}, err
	}
	// The app would lose what it keeps in a folder of the image each time that it
	// starts, so each one of them has a volume, unless a person put something else there.
	dataFolders := slices.DeleteFunc(got.folders, func(folder string) bool {
		return order.Document.Fills(folder) || slices.ContainsFunc(order.Volumes, func(m app.Mount) bool { return m.Folder == folder })
	})
	if err := app.CheckDataFolders(dataFolders); err != nil {
		return configuration{}, fmt.Errorf("the image %s %w", order.Document.Image, err)
	}
	mounts := slices.Clone(order.Volumes)
	for _, folder := range dataFolders {
		mounts = append(mounts, app.Mount{Volume: app.DataVolume(madeRevision(order), folder), Folder: folder, New: true})
	}
	// So the unit is the same once the server knows the volumes of the image too.
	slices.SortFunc(mounts, func(a, b app.Mount) int { return strings.Compare(a.Folder, b.Folder) })
	c := configuration{
		app: order.App, operation: madeRevision(order), document: *order.Document, image: got,
		arguments: arguments, check: check, variables: variables, files: files, secretFiles: secretFiles,
		mounts: mounts, dataFolders: dataFolders, dependencies: order.Dependencies,
	}
	if _, err := c.unit(); err != nil {
		return configuration{}, err
	}
	if err := waitForDependencies(ctx, order, journal); err != nil {
		if order.Import == "" || interrupted(ctx) {
			return configuration{}, err
		}
		c.unmet = reasonOf(ctx, err)
	}
	// The secrets come after the wait, which can take minutes and end without the app.
	if err := c.createSecrets(ctx); err != nil {
		return configuration{}, err
	}
	return c, createVolumes(ctx, order, c.mounts)
}

// imageFor gets the image that an order gives to the app, from the registry unless the
// app keeps it on the machine. From then on, the journal says that the operation needs it.
func (a *Apps) imageFor(ctx context.Context, order app.Order, credential *app.RegistryCredential, journal Journal) (image, error) {
	a.images.getting.RLock()
	defer a.images.getting.RUnlock()
	got, err := a.keptOrDownloaded(ctx, order, credential, journal)
	if err != nil {
		return image{}, err
	}
	return got, journal.Keep(func(m *Made) { m.ImageID = got.id })
}

func (a *Apps) keptOrDownloaded(ctx context.Context, order app.Order, credential *app.RegistryCredential, journal Journal) (image, error) {
	if order.Action == app.GoBack || order.GivesAgain() || order.Import != "" {
		kept, found, err := keptImage(ctx, order)
		if err != nil || found {
			return kept, err
		}
	}
	if err := journal.Begin(app.Downloading); err != nil {
		return image{}, err
	}
	return a.download(ctx, order, credential)
}

// letGoImage says that the app of an import has its image now, or will never exist, so
// that nothing but the app keeps the image.
func (a *Apps) letGoImage(order app.Order) {
	if order.Import == "" {
		return
	}
	if err := a.images.letGo(order.Import, order.Image); err != nil { // which keeps it for longer
		slog.Error("could not write down that an import does not need an image anymore", "import", order.Import, "error", err)
	}
}

// madeRevision returns the ID of the operation that made the revision that an order gives
// to its app. It is another one than the operation of the order only if the order
// GivesAgain.
func madeRevision(order app.Order) string { return cmp.Or(order.Revision, order.Operation) }

// clear removes what prepare left of the app of an order, which will not exist, except
// for the image. It goes on after a failure, so that as little as possible stays.
func (a *Apps) clear(ctx context.Context, order app.Order) error {
	of := order.App
	a.reserving.Lock()
	defer a.reserving.Unlock()
	written, err := units()
	if err != nil {
		return err
	}
	err = removeUnfinishedUnit(of.ID)
	if slices.ContainsFunc(written, func(unit thing) bool { return unit.labels[appLabel] == of.ID }) {
		err = errors.Join(err, removeUnit(ctx, of.ID))
	}
	return errors.Join(err, removeSecrets(ctx, ofApp(of.ID)), removeFiles(of.ID), removeVolumesOf(ctx, order.Operation),
		removeUnusedNetwork(ctx, of.Project))
}

// start makes an app run from now on, and waits until it is ready. One that runs
// already goes on as it is, whatever happened to the ones that it depends on. One that is
// waiting for its next attempt gets it at once. If the app does not become ready, systemd
// goes on trying.
func start(ctx context.Context, order app.Order, journal Journal) (applied bool, err error) {
	appID := order.App.ID
	made, err := journal.Made()
	if err != nil {
		return false, err
	}
	if made.Replaced {
		err = refuseFoundContainerOfOthers(ctx, appID)
	} else {
		err = refuseContainerOfOthers(ctx, appID)
	}
	if err != nil {
		return false, err
	}
	now, err := look(ctx, appID)
	if err != nil {
		return false, err
	}
	if now.phase != running {
		if err := waitForDependencies(ctx, order, journal); err != nil {
			return false, err
		}
		if now, err = look(ctx, appID); err != nil { // which can be long after the first time
			return false, err
		}
	}
	if now.phase != running {
		if err := checkOnce(ctx, order.App, journal, checkImage); err != nil {
			return false, err
		}
	}
	step := app.Starting
	if now.phase == running {
		step = app.Checking
	}
	if err := journal.Begin(step); err != nil { // from here on, it is too late to cancel
		return false, err
	}
	if _, err := startWithMachine(ctx, appID, true); err != nil {
		return false, err
	}
	if now.phase == running {
		return true, checkUntilReady(ctx, appID, order.ReadyTimeout, journal)
	}
	if now.phase == waiting && made.Began.IsZero() {
		if err := stopUnit(ctx, appID); err != nil { // or its next failure would wait for longer
			return true, err
		}
	}
	return true, startUnit(ctx, appID, order.ReadyTimeout, journal)
}

// stop makes an app stay stopped until someone starts it, also when the machine
// starts again.
func stop(ctx context.Context, appID string, journal Journal) (applied bool, err error) {
	if err := journal.Begin(app.Stopping); err != nil {
		return false, err
	}
	changed, err := startWithMachine(ctx, appID, false)
	if err != nil {
		return false, err
	}
	if err := stopUnit(ctx, appID); err != nil {
		if changed && !interrupted(ctx) {
			_, undoErr := startWithMachine(ctx, appID, true)
			err = withCleanup(err, undoErr)
		}
		return false, err
	}
	return true, nil
}

// restart stops the container of an app, if it runs, and then does what start does. The
// app goes on running while it waits for the ones that it depends on, and if Podman cannot
// list the containers or read its image, because it could not start the app again.
func restart(ctx context.Context, order app.Order, journal Journal) (applied bool, err error) {
	made, err := journal.Made()
	if err != nil {
		return false, err
	}
	if !made.Replaced {
		if err := waitForDependencies(ctx, order, journal); err != nil {
			return false, err
		}
		if err := checkOnce(ctx, order.App, journal, checkListingAndImage); err != nil {
			return false, err
		}
		if err := journal.Begin(app.Stopping); err != nil {
			return false, err
		}
		if err := stopUnit(ctx, order.App.ID); err != nil {
			return false, err
		}
		if err := journal.Keep(func(m *Made) { m.Replaced = true }); err != nil {
			return false, err
		}
	}
	return start(ctx, order, journal)
}

// checkOnce checks an app before its operation changes anything, unless the operation did
// that before an interruption. What it began since would only stay half done.
func checkOnce(ctx context.Context, of app.App, journal Journal, check func(context.Context, app.App) error) error {
	made, err := journal.Made()
	if err != nil || made.CanStart {
		return err
	}
	if err := check(ctx, of); err != nil {
		return err
	}
	return journal.Keep(func(m *Made) { m.CanStart = true })
}

func checkListingAndImage(ctx context.Context, of app.App) error {
	if err := CheckListing(ctx); err != nil {
		return err
	}
	return checkImage(ctx, of)
}

// remove removes an app with all that Nori created for it, and the network of its
// project with the last app. The volumes stay, and DeleteUnusedImages deletes its images.
// Doing it again after it failed removes what is left.
func (a *Apps) remove(ctx context.Context, of app.App, journal Journal) (applied bool, err error) {
	if err := journal.Begin(app.Stopping); err != nil {
		return false, err
	}
	if err := a.removeApp(ctx, of.ID); err != nil {
		return false, err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if err := removeUnusedNetwork(ctx, of.Project); err != nil {
		return false, err
	}
	return true, nil
}

// removeApp stops an app, if it runs, and removes all that Nori created only for it.
func (a *Apps) removeApp(ctx context.Context, appID string) error {
	if err := stopForGood(ctx, appID); err != nil {
		return err
	}
	if err := removeContainers(ctx, appID); err != nil {
		return err
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if err := removeUnit(ctx, appID); err != nil { // with its config files
		return err
	}
	return errors.Join(removeSecrets(ctx, ofApp(appID)), removeFiles(appID))
}

// removeContainers removes what is left of the containers of an app that is stopped.
// Podman removes one when it stops, unless something killed Podman first, such as a loss of
// power.
func removeContainers(ctx context.Context, appID string) error {
	listed, err := listContainers(ctx)
	if err != nil {
		return err
	}
	for _, c := range listed {
		if c.appID() != appID {
			continue
		}
		if _, err := run(ctx, "rm", "--force", "--ignore", "--volumes", c.name()); err != nil {
			return fmt.Errorf("cannot remove the container of the app: %w", err)
		}
	}
	return nil
}

// refuseContainerOfOthers returns a foreignContainerError if the machine has a container
// with the name of the one of an app, and Nori did not create it. Starting the unit would
// remove it.
func refuseContainerOfOthers(ctx context.Context, appID string) error {
	listed, err := listContainers(ctx)
	if err != nil {
		return err
	}
	for _, c := range listed {
		if c.name() == containerName(appID) && c.appID() == "" {
			return foreignContainerError{c.name()}
		}
	}
	return nil
}

// refuseFoundContainerOfOthers is refuseContainerOfOthers for an app that its operation
// stopped. Such an app has to start again, so only a container that is there keeps it from
// that: while Podman cannot list them, systemd goes on trying.
func refuseFoundContainerOfOthers(ctx context.Context, appID string) error {
	err := inCheckLimit(ctx, func(ctx context.Context) error { return refuseContainerOfOthers(ctx, appID) })
	if _, isThere := errors.AsType[foreignContainerError](err); isThere || interrupted(ctx) {
		return err
	}
	if err != nil {
		slog.Warn("could not check whether a container of someone else has the name of the one of an app, which starts anyway", "app", appID, "error", err)
	}
	return nil
}

type foreignContainerError struct{ name string }

func (e foreignContainerError) Error() string {
	return fmt.Sprintf("the machine has the container %s, which Nori did not create and does not replace", e.name)
}

// forgetFailures makes systemd forget that an app failed. One that runs goes on as it
// is.
func forgetFailures(ctx context.Context, appID string) error {
	_, err := systemd.Control(ctx, "reset-failed", service(appID))
	return err
}

func stopUnit(ctx context.Context, appID string) error {
	_, err := systemd.Control(ctx, "stop", service(appID))
	return err
}

// startUnit starts the container of an app that does not run, and returns why the
// app did not become ready in its time, if it did not. systemd goes on trying then.
func startUnit(ctx context.Context, appID, timeout string, journal Journal) error {
	if err := findFirstAttempt(ctx, appID, journal); err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	if err := journal.Start(boot); err != nil {
		return err
	}
	if _, err := startOnce(ctx, appID, journal, tried); err != nil {
		return err
	}
	return checkUntilReady(ctx, appID, timeout, journal)
}

// findFirstAttempt writes Made.Tried down if an interruption came before the end of the first
// attempt to start an app, and that attempt ended since. systemd goes on with an app without
// Nori, and the time that the app has must not start over because of that.
func findFirstAttempt(ctx context.Context, appID string, journal Journal) error {
	made, err := journal.Made()
	if err != nil || made.Began.IsZero() || !made.Tried.IsZero() {
		return err
	}
	now, err := look(ctx, appID)
	if err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	tried := made.Began
	switch {
	case boot != made.Boot, now.phase == waiting:
	case now.phase == ended, now.failures == 0 && now.phase != running:
		return nil // systemd never heard of it, or the attempt goes on
	case now.failures == 0:
		tried = time.Now().Add(-now.ran)
	}
	return journal.Keep(func(m *Made) { m.Tried = tried })
}

// tried is Made.Tried, for keptTime.
func tried(m *Made) *time.Time { return &m.Tried }

// startOnce starts the container of an app, and returns when the first attempt ended, or when
// it took all of startLimit, and keeps that. An operation that did it before it was
// interrupted does it again only if systemd does not run the app anymore, as after the
// machine started again.
func startOnce(ctx context.Context, appID string, journal Journal, of func(*Made) *time.Time) (time.Time, error) {
	made, err := journal.Made()
	if err != nil {
		return time.Time{}, err
	}
	if kept := *of(&made); !kept.IsZero() {
		now, err := look(ctx, appID)
		if err != nil {
			return time.Time{}, err
		}
		if now.phase != ended {
			return kept, nil
		}
	}
	limit, err := time.ParseDuration(startLimit)
	if err != nil {
		return time.Time{}, err
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if _, err := systemd.Control(limited, "start", service(appID)); err != nil {
		if ctx.Err() != nil {
			return time.Time{}, context.Cause(ctx) // systemd goes on with the attempt
		}
		// Only the first attempt failed, or systemd did not say in time how it ended. So what
		// systemd says of the app decides.
		slog.Warn("an app did not start at once", "app", appID, "error", err)
	}
	return keptTime(journal, of)
}

// checkUntilReady waits until an app is ready, unless it became so before the operation was
// interrupted, and writes that down.
func checkUntilReady(ctx context.Context, appID, timeout string, journal Journal) error {
	if err := journal.Begin(app.Checking); err != nil {
		return err
	}
	made, err := journal.Made()
	if err != nil || made.Stays {
		return err
	}
	if err := findFirstAttempt(ctx, appID, journal); err != nil {
		return err
	}
	since, err := keptTime(journal, tried)
	if err != nil {
		return err
	}
	if err := waitUntilReady(ctx, appID, timeout, since); err != nil {
		return err
	}
	return staysFromNowOn(journal)
}

// staysFromNowOn writes Made.Stays down.
func staysFromNowOn(journal Journal) error {
	return journal.Keep(func(m *Made) { m.Stays = true })
}

// keptTime returns a time of an operation, which is now if the operation has none yet.
func keptTime(journal Journal, of func(*Made) *time.Time) (time.Time, error) {
	made, err := journal.Made()
	if err != nil {
		return time.Time{}, err
	}
	if kept := *of(&made); !kept.IsZero() {
		return kept, nil
	}
	now := time.Now()
	return now, journal.Keep(func(m *Made) { *of(m) = now })
}

// whereToLook says how a person finds out what happened to an app, besides what the app
// wrote itself.
func whereToLook(appID string) string {
	return "What systemd and Podman say about it is on the machine: journalctl --user --unit " + service(appID)
}

// times says how often an app ended, before the exit code that it ended with.
func times(n int) string {
	if n == 1 {
		return "once,"
	}
	return fmt.Sprintf("%d times, the last time", n)
}

// wait waits for a while, or returns why ctx ended before.
func wait(ctx context.Context, interval time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(interval):
		return nil
	}
}

// States returns the status of each app of this machine that did not end for good, or
// that is not as the server recorded it. systemd forgets the others, or says that they
// failed. While Podman cannot list the containers, the ones that failed and the jobs that
// ended are there too, and each one has the reason.
//
// It asks Podman for the containers only if an app needs one. It then asks how they are too,
// and leaves out what is different in them if Podman does not say it in time.
func States(ctx context.Context, recorded app.Recorded) (app.Statuses, error) {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return nil, err
	}
	seen, err := lookAtAll(ctx, slices.Sorted(maps.Keys(recorded))...)
	if err != nil {
		return nil, err
	}
	limited, cancel := context.WithTimeout(ctx, statesLimit)
	defer cancel()
	found, err := healthOf(limited, seen)
	unlisted, isUnlisted := errors.AsType[ListingError](err)
	if err != nil && !isUnlisted {
		return nil, err
	}
	if isUnlisted {
		slog.Error("could not find out how the apps are", "error", err)
	}
	statuses := app.Statuses{}
	for id, now := range seen {
		goesOn := now.phase != ended && now.phase != endedWell
		switch {
		case isUnlisted && (goesOn || now.failed || now.phase == endedWell):
			statuses[id] = now.statusBecause(unlisted.Cause.stateReason())
		case goesOn:
			statuses[id] = now.status(ready, found[id])
		}
	}
	var containers map[string]app.Drift
	if !isUnlisted {
		containers, err = compareContainers(limited, recorded, seen)
	}
	// That Podman does not say how the containers are is no drift, and hides no other one.
	_, isUnchecked := errors.AsType[uncheckedContainerError](err)
	if err != nil && !isUnlisted && !isUnchecked {
		return nil, err
	}
	drift, err := findDrift(ctx, recorded, seen, containers)
	if err != nil {
		return nil, err
	}
	for id, differences := range drift {
		status, isThere := statuses[id]
		switch {
		case isThere:
		case seen[id].failed:
			status.State = app.StateFailed
		default:
			status.State = app.StateStopped
		}
		status.Drift = differences
		statuses[id] = status
	}
	return statuses, nil
}

// healthOf is healthOfApps for the apps of a machine as systemd sees them. If none runs, it
// only finds out whether Podman can list the containers, for the ones that systemd starts
// or gave up on: that can be why they do not run. A job that ended needs it too, because
// Podman has to say how.
func healthOf(ctx context.Context, seen map[string]appearance) (map[string]health, error) {
	runs, isTried := false, false
	for _, now := range seen {
		runs = runs || now.phase == running
		isTried = isTried || now.phase != ended || now.failed
	}
	switch {
	case runs:
		return healthOfApps(ctx)
	case isTried:
		return nil, checkListingWithin(ctx, statesLimit)
	default:
		return nil, nil //nolint:nilnil // no app runs, so none has a health
	}
}

// ForgetFailures makes systemd forget how many times an app failed, once it ran for
// long enough in a row. Then the next wait is the shortest one again. The container
// goes on as it is. It does so until ctx is done.
func ForgetFailures(ctx context.Context) error {
	stable, err := time.ParseDuration(stableTime)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		next := stable
		seen, err := lookAtAll(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not see which apps run well again", "error", err)
		}
		for id, now := range seen {
			if now.phase != running || now.failures == 0 {
				continue // if it starts later than this, it is not stable before the next look
			}
			if now.ran < stable {
				next = min(next, stable-now.ran)
				continue
			}
			if err := forgetFailures(ctx, id); err != nil && ctx.Err() == nil {
				slog.Error("could not forget the failures of an app that runs well again", "app", id, "error", err)
			}
		}
		if err := wait(ctx, next); err != nil {
			return nil //nolint:nilerr // the agent is stopping
		}
	}
	return nil
}
