package podman

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
func OpenApps(data string, unmanaged []string) *Apps {
	return &Apps{
		Unmanaged: unmanaged,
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
	// stuckLimit is how long an operation tries again that cannot go on, since the last time
	// that it wrote something new down.
	stuckLimit = "15m"
	// readyLimit is how long an app has to become ready, since the end of its first start,
	// if its document does not say it.
	readyLimit = "2m"
	// stableTime is how long an app has to run in a row for its failures to be
	// forgotten.
	stableTime = "10m"
)

// checkInterval is how often Nori looks at an app that has to become ready.
const checkInterval = 500 * time.Millisecond

// ErrInterrupted means that Nori or the machine is stopping, or that someone cancelled the
// operation, so that nobody knows how it would have ended.
var ErrInterrupted = errors.New("nori or the machine is stopping, or someone cancelled the operation")

// stuckError means that an operation could not ask or do something now, and begins again from
// its notes a while later, as interruptionBy says.
type stuckError struct{ error }

func (e stuckError) Error() string { return "cannot go on now: " + e.error.Error() }

func (e stuckError) Unwrap() error { return e.error }

// operation is an order that this machine carries out, with what that needs besides it.
type operation struct {
	apps         *Apps
	order        app.Order
	confidential app.Confidential
	notes        Notes
	goesOn       bool // after an interruption that came once it was underway
}

// CarryOut does what an order says, which was checked. It fails only if something
// interrupted it, or keeps it from going on now. Doing the same order again then goes on from
// what the notes say, or from the beginning if that changes nothing. It leaves nothing of what is
// confidential, which the order needs only to begin.
func (a *Apps) CarryOut(ctx context.Context, order app.Order, confidential app.Confidential, notes Notes) (app.Outcome, error) {
	made, err := notes.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	o := &operation{a, order, confidential, notes, made.isUnderway()}
	if order.Recorded != nil {
		if err := o.checkRecorded(ctx); err != nil {
			return o.outcomeOf(ctx, false, err)
		}
	}
	outcome, err := o.carryOut(ctx)
	if err != nil || !order.Action.KeepsApp() || !outcome.Applied && order.Recorded == nil {
		return outcome, err
	}
	if made, err = notes.Made(); err != nil {
		return app.Outcome{}, err
	}
	// What runs after a change that could not go back can be the container of the change.
	if outcome.Applied || made.Failure == "" || made.Restored {
		keepContainer(ctx, order.App.ID, made.gaveContainer(outcome.Applied))
	}
	if outcome.Applied {
		if err := acceptImages(order.App.ID); err != nil {
			return app.Outcome{}, err
		}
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
func (o *operation) checkRecorded(ctx context.Context) error {
	made, err := o.notes.Made()
	if err != nil || made.Checked {
		return err
	}
	if err := refuseDrift(ctx, o.order); err != nil {
		return err
	}
	id := o.order.App.ID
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
	if kept.Unit != unitOf(unit) || !kept.hasAccepted(imagesOf(unit)) {
		if err := keepWritten(id, unit); err != nil {
			return err
		}
		if err := acceptImages(id); err != nil {
			return err
		}
	}
	return o.notes.Keep(func(m *Made) { m.Checked = true })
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
		return answerError{app.DriftError{Drift: drift[id]}}
	}
	// To start an app that runs replaces nothing, and an app has to stop whenever someone
	// wants that.
	if (order.Action == app.Start || order.Action == app.Stop) && !interrupted(ctx) {
		return nil
	}
	return unchecked
}

func (o *operation) carryOut(ctx context.Context) (app.Outcome, error) {
	switch o.order.Action {
	case app.Create:
		return o.create(ctx)
	case app.Change, app.GoBack, app.UpdateImage:
		return o.change(ctx)
	case app.Start:
		applied, err := o.start(ctx)
		return o.outcomeOf(ctx, applied, err)
	case app.Stop:
		applied, err := o.stop(ctx)
		return o.outcomeOf(ctx, applied, err)
	case app.Restart:
		applied, err := o.restart(ctx)
		return o.outcomeOf(ctx, applied, err)
	case app.Run:
		applied, err := o.runAgain(ctx)
		if errors.Is(err, errJobStopped) || errors.Is(err, ErrNeverStarted) {
			return app.Outcome{Result: app.Cancelled, Applied: applied}, nil
		}
		return o.outcomeOf(ctx, applied, err)
	case app.Download:
		return o.downloadAll(ctx)
	case app.Apply, app.ReplaceSecret:
		return o.apply(ctx)
	case app.Remove:
		applied, err := o.remove(ctx)
		return o.outcomeOf(ctx, applied, err)
	case app.DeleteVolume:
		applied, err := o.deleteVolume(ctx)
		return o.outcomeOf(ctx, applied, err)
	case app.RemoveProject:
		applied, err := o.removeProject(ctx)
		return o.outcomeOf(ctx, applied, err)
	default:
		return o.outcomeOf(ctx, false, errors.New("the machine does not know the action of the operation"))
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
func (o *operation) outcomeOf(ctx context.Context, applied bool, err error) (app.Outcome, error) {
	if err == nil {
		return app.Outcome{Result: app.Succeeded, Applied: true}, nil
	}
	if interruption := o.interruptionBy(ctx, err); interruption != nil {
		return app.Outcome{}, interruption
	}
	unknown := !applied && o.order.Action == app.ReplaceSecret && !o.keepsValue(err)
	return app.Outcome{Result: app.Failed, Reason: app.Printable(reasonOf(ctx, err)), Applied: applied, Unrestored: unknown}, nil
}

// interruptionBy returns why a failure does not say yet how the operation ends, or nil if it
// does. Then the operation leaves everything as it is.
//
// An operation that goes on after an interruption, or that stopped its app, can be all that
// starts the app again. So only an answerError ends it, until it was stuck for stuckLimit.
func (o *operation) interruptionBy(ctx context.Context, failure error) error {
	if interrupted(ctx) {
		return ErrInterrupted
	}
	if stuck, isStuck := errors.AsType[stuckError](failure); isStuck {
		return stuck
	}
	if _, isAnswer := errors.AsType[answerError](failure); isAnswer {
		return nil
	}
	made, err := o.notes.Made()
	if err != nil {
		return err
	}
	if !o.goesOn && !made.canHaveStopped(o.order) {
		return nil
	}
	limit, err := time.ParseDuration(stuckLimit)
	if err != nil {
		return err
	}
	if since := o.notes.Stuck(app.Printable(reasonOf(ctx, failure))); time.Since(since) >= limit {
		return nil
	}
	return stuckError{failure}
}

// interrupted reports whether Nori or the machine is stopping, or someone cancelled the
// operation. systemd stops the apps at the same time as Nori, so an app can end before Nori
// hears that it has to.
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
func (o *operation) create(ctx context.Context) (app.Outcome, error) {
	made, err := o.notes.Made()
	if err != nil {
		return app.Outcome{}, err
	}
	if !made.isPrepared() {
		if err := o.prepare(ctx); err != nil {
			if interrupted(ctx) {
				return app.Outcome{}, ErrInterrupted
			}
			o.apps.letGoImage(o.order)
			return o.outcomeOf(ctx, false, withCleanup(err, o.apps.clear(ctx, o.order)))
		}
		if made, err = o.notes.Made(); err != nil {
			return app.Outcome{}, err
		}
	}
	o.apps.letGoImage(o.order)
	if made.Unmet != "" {
		return createdOnly(made, made.Unmet), nil
	}
	if o.order.Document.Job {
		err = o.runJob(ctx)
	} else {
		err = o.startUnit(ctx, o.order.Document.ReadyTimeout)
		if err == nil {
			_, err = setStartWithMachine(ctx, o.order.App.ID, true)
		}
	}
	if o.order.Import != "" && errors.Is(err, ErrNeverStarted) {
		return createdOnly(made, errImportCancelled.Error()), nil
	}
	outcome, interruption := o.outcomeOf(ctx, true, err)
	if interruption != nil {
		return app.Outcome{}, interruption
	}
	if err != nil && !o.order.Document.Job {
		if err := stopUnit(ctx, o.order.App.ID); err != nil {
			slog.Error("could not stop an app that did not become ready", "app", o.order.App.ID, "error", err)
		}
	}
	return made.withImage(outcome), nil
}

// createdOnly is how the creation of an app ended that did not start it, for a reason.
func createdOnly(made Made, why string) app.Outcome {
	return made.withImage(app.Outcome{Result: app.Failed, Reason: app.Printable(why), Applied: true})
}

// prepare does all that comes before the container. It can run again after an
// interruption. If it fails, what is left goes with clear, except for the settings that
// all apps share. DeleteUnusedImages deletes the image.
func (o *operation) prepare(ctx context.Context) error {
	prepared, err := o.obtain(ctx)
	if err != nil {
		return err
	}
	content, err := prepared.unit()
	if err != nil {
		return err
	}
	o.apps.reserving.Lock()
	defer o.apps.reserving.Unlock()
	if prepared.unmet == "" { // otherwise, whoever starts the app opens them
		if err := checkPorts(ctx, o.order.App.ID, o.order.Document.Ports); err != nil {
			return err
		}
	}
	if err := reserve(ctx, o.order.App, false); err != nil {
		return err
	}
	if err := writeUnit(ctx, o.order.App.ID, content); err != nil {
		return err
	}
	return o.notes.Keep(prepared.keepIn)
}

// errNoNewerImage means that the app of an order to update its image has the newest one.
var errNoNewerImage = errors.New("the app has the newest version of its image")

// obtain gets the image of an order, waits for the apps that it depends on, and gives
// Podman what the unit of the app needs besides the image. It changes nothing that runs,
// and can run again after an interruption. If it fails, what is left are the image, and
// the config files, secrets and volumes of the operation.
func (o *operation) obtain(ctx context.Context) (configuration, error) {
	variables, err := deliver(o.order, o.confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	secretFiles, err := deliverFiles(o.order, o.confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	var check []app.Hidden
	if o.order.Document.HealthCheck != nil {
		if check, err = o.order.Document.HealthCheck.Command(o.confidential.Secrets); err != nil {
			return configuration{}, err
		}
	}
	if err := checkLimits(ctx, *o.order.Document); err != nil {
		return configuration{}, err
	}
	got, err := o.imageFor(ctx)
	if err != nil {
		return configuration{}, err
	}
	if o.order.Action == app.UpdateImage && isSame(ctx, got, o.order.Image) {
		return configuration{}, errNoNewerImage
	}
	arguments, err := o.order.Document.Arguments(got.program, o.confidential.Secrets)
	if err != nil {
		return configuration{}, err
	}
	files, err := writeFiles(o.order)
	if err != nil {
		return configuration{}, err
	}
	// The app would lose what it keeps in a folder of the image each time that it
	// starts, so each one of them has a volume, unless a person put something else there.
	dataFolders := slices.DeleteFunc(got.folders, func(folder string) bool {
		return o.order.Document.Fills(folder) || slices.ContainsFunc(o.order.Volumes, func(v app.PlacedVolume) bool { return v.Folder == folder })
	})
	if err := app.CheckDataFolders(dataFolders); err != nil {
		return configuration{}, fmt.Errorf("the image %s %w", o.order.Document.Image, err)
	}
	placed := slices.Clone(o.order.Volumes)
	for _, folder := range dataFolders {
		placed = append(placed, app.PlacedVolume{Volume: app.DataVolume(madeRevision(o.order), folder), Folder: folder, New: true})
	}
	// So the unit is the same once the server knows the volumes of the image too.
	slices.SortFunc(placed, func(a, b app.PlacedVolume) int { return strings.Compare(a.Folder, b.Folder) })
	c := configuration{
		app: o.order.App, operation: madeRevision(o.order), document: *o.order.Document, image: got,
		arguments: arguments, check: check, variables: variables, files: files, secretFiles: secretFiles,
		volumes: placed, dataFolders: dataFolders, dependencies: o.order.Dependencies,
	}
	if _, err := c.unit(); err != nil {
		return configuration{}, err
	}
	if err := o.waitForDependencies(ctx); err != nil {
		if o.order.Import == "" || interrupted(ctx) {
			return configuration{}, err
		}
		c.unmet = reasonOf(ctx, err)
	}
	// The secrets come after the wait, which can take minutes and end without the app.
	if err := c.createSecrets(ctx); err != nil {
		return configuration{}, err
	}
	if err := createVolumes(ctx, o.order, c.volumes); err != nil {
		return configuration{}, err
	}
	return c, nil
}

// imageFor gets the image that an order gives to the app, from the registry unless the
// app keeps it on the machine. From then on, the notes say that the operation needs it.
func (o *operation) imageFor(ctx context.Context) (image, error) {
	o.apps.images.getting.RLock()
	defer o.apps.images.getting.RUnlock()
	got, err := o.keptOrDownloaded(ctx)
	if err != nil {
		return image{}, err
	}
	if err := o.notes.Keep(func(m *Made) { m.ImageID = got.id }); err != nil {
		return image{}, err
	}
	return got, nil
}

func (o *operation) keptOrDownloaded(ctx context.Context) (image, error) {
	if o.order.Action == app.GoBack || o.order.GivesAgain() || o.order.Import != "" {
		kept, found, err := keptImage(ctx, o.order)
		if err != nil || found {
			return kept, err
		}
	}
	if err := o.notes.Begin(app.Downloading); err != nil {
		return image{}, err
	}
	credential := o.confidential.Registry
	if o.confidential.RegistryLater {
		var err error
		if credential, err = o.notes.Credential(ctx); err != nil {
			return image{}, err
		}
	}
	return o.apps.download(ctx, o.order, credential)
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
	onDisk, err := units()
	if err != nil {
		return err
	}
	err = removeUnfinishedUnit(of.ID)
	if slices.ContainsFunc(onDisk, func(unit belonging) bool { return unit.labels[appLabel] == of.ID }) {
		err = errors.Join(err, removeUnit(ctx, of.ID))
	}
	return errors.Join(err, removeSecrets(ctx, ofApp(of.ID)), removeFiles(of.ID), removeVolumesOf(ctx, order.Operation),
		removeUnusedNetwork(ctx, of.Project))
}

// start makes an app run from now on, and waits until it is ready. One that runs
// already goes on as it is, whatever happened to the ones that it depends on. One that is
// waiting for its next attempt gets it at once. If the app does not become ready, systemd
// goes on trying.
func (o *operation) start(ctx context.Context) (applied bool, err error) {
	appID := o.order.App.ID
	made, err := o.notes.Made()
	if err != nil {
		return false, err
	}
	if made.CanStart { // then the operation can have stopped the app, before an interruption too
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
		if err := o.waitForDependencies(ctx); err != nil {
			return false, err
		}
		if now, err = look(ctx, appID); err != nil { // which can be long after the first time
			return false, err
		}
	}
	if now.phase != running {
		if err := o.checkOnce(ctx, checkImage); err != nil {
			return false, err
		}
	}
	step := app.Starting
	if now.phase == running {
		step = app.Checking
	}
	if err := o.notes.Begin(step); err != nil { // from here on, it is too late to cancel
		return false, err
	}
	if _, err := setStartWithMachine(ctx, appID, true); err != nil {
		return false, err
	}
	if now.phase == running {
		return true, o.checkUntilReady(ctx, o.order.ReadyTimeout)
	}
	if now.phase == waiting && made.Began.IsZero() {
		if err := stopUnit(ctx, appID); err != nil { // or its next failure would wait for longer
			return true, err
		}
	}
	return true, o.startUnit(ctx, o.order.ReadyTimeout)
}

// stop makes an app stay stopped until someone starts it, also when the machine
// starts again.
func (o *operation) stop(ctx context.Context) (applied bool, err error) {
	if err := o.notes.Begin(app.Stopping); err != nil {
		return false, err
	}
	changed, err := setStartWithMachine(ctx, o.order.App.ID, false)
	if err != nil {
		return false, err
	}
	if err := stopUnit(ctx, o.order.App.ID); err != nil {
		if changed && !interrupted(ctx) {
			_, undoErr := setStartWithMachine(ctx, o.order.App.ID, true)
			err = withCleanup(err, undoErr)
		}
		return false, err
	}
	return true, nil
}

// restart stops the container of an app, if it runs, and then does what start does. The
// app goes on running while it waits for the ones that it depends on, and if Podman cannot
// list the containers or read its image, because it could not start the app again.
func (o *operation) restart(ctx context.Context) (applied bool, err error) {
	made, err := o.notes.Made()
	if err != nil {
		return false, err
	}
	if !made.Replaced {
		if _, err := readUnit(o.order.App.ID); err != nil { // without one, systemd can have nothing to stop
			return false, err
		}
		if err := o.waitForDependencies(ctx); err != nil {
			return false, err
		}
		if err := o.checkOnce(ctx, checkListingAndImage); err != nil {
			return false, err
		}
		if err := o.notes.Begin(app.Stopping); err != nil {
			return false, err
		}
		if err := stopUnit(ctx, o.order.App.ID); err != nil {
			return false, err
		}
		if err := o.notes.Keep(func(m *Made) { m.Replaced = true }); err != nil {
			return false, err
		}
	}
	return o.start(ctx)
}

// checkOnce checks an app before its operation changes anything, unless the operation did
// that before an interruption. What it began since would only stay half done.
func (o *operation) checkOnce(ctx context.Context, check func(context.Context, app.App) error) error {
	made, err := o.notes.Made()
	if err != nil || made.CanStart {
		return err
	}
	if err := check(ctx, o.order.App); err != nil {
		return err
	}
	return o.notes.Keep(func(m *Made) { m.CanStart = true })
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
func (o *operation) remove(ctx context.Context) (applied bool, err error) {
	if err := o.notes.Begin(app.Stopping); err != nil {
		return false, err
	}
	if err := o.apps.removeApp(ctx, o.order.App.ID); err != nil {
		return false, err
	}
	o.apps.reserving.Lock()
	defer o.apps.reserving.Unlock()
	if err := removeUnusedNetwork(ctx, o.order.App.Project); err != nil {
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
		if err := act(ctx, nil, "rm", "--force", "--ignore", "--volumes", c.name()); err != nil {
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
			return answerError{foreignContainerError{c.name()}}
		}
	}
	return nil
}

// refuseFoundContainerOfOthers is refuseContainerOfOthers for an app that its operation
// stopped, or can have stopped before an interruption. Such an app has to start again, so only
// a container that is there keeps it from that: while Podman cannot list them, systemd goes on
// trying.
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

// resetFailed makes systemd forget that an app failed. One that runs goes on as it
// is.
func resetFailed(ctx context.Context, appID string) error {
	_, err := systemd.Control(ctx, "reset-failed", service(appID))
	return err
}

func stopUnit(ctx context.Context, appID string) error {
	_, err := systemd.Control(ctx, "stop", service(appID))
	return err
}

// startUnit starts the container of an app that does not run, and returns why the
// app did not become ready in its time, if it did not. systemd goes on trying then.
func (o *operation) startUnit(ctx context.Context, timeout string) error {
	if err := o.findFirstAttempt(ctx, given); err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	if err := o.notes.Start(boot); err != nil {
		return err
	}
	if _, err := o.startOnce(ctx, given); err != nil {
		return err
	}
	return o.checkUntilReady(ctx, timeout)
}

// firstAttempt is what an operation keeps of the first attempt to start a container: when it
// began, in which start of the machine, and when it ended.
type firstAttempt struct {
	began *time.Time
	boot  *string
	tried *time.Time
}

// given is the attempt with what the operation gives to the app.
func given(m *Made) firstAttempt { return firstAttempt{&m.Began, &m.Boot, &m.Tried} }

// givenBack is the attempt with what the app had before a change that goes back.
func givenBack(m *Made) firstAttempt {
	return firstAttempt{&m.BeganAgain, &m.BootAgain, &m.TriedAgain}
}

// findFirstAttempt writes down when the first attempt to start an app ended, if an
// interruption came before that end and the attempt ended since. systemd goes on with an app
// without Nori, and the time that the app has must not start over because of that.
func (o *operation) findFirstAttempt(ctx context.Context, of func(*Made) firstAttempt) error {
	made, err := o.notes.Made()
	if err != nil {
		return err
	}
	first := of(&made)
	if first.began.IsZero() || !first.tried.IsZero() {
		return nil
	}
	now, err := look(ctx, o.order.App.ID)
	if err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	tried := *first.began
	switch {
	case boot != *first.boot, now.phase == waiting:
	case now.phase == ended, now.failures == 0 && now.phase != running:
		return nil // systemd never heard of it, or the attempt goes on
	case now.failures == 0:
		// If a change goes back before it stopped the app, the app can run since long before.
		if since := time.Now().Add(-now.ran); since.After(tried) {
			tried = since
		}
	}
	return o.notes.Keep(func(m *Made) { *of(m).tried = tried })
}

// startOnce starts the container of an app, and returns when the first attempt ended, or when
// it took all of startLimit, and keeps that. An operation that did it before it was
// interrupted does it again only if systemd does not run the app anymore, as after the
// machine started again.
func (o *operation) startOnce(ctx context.Context, of func(*Made) firstAttempt) (time.Time, error) {
	made, err := o.notes.Made()
	if err != nil {
		return time.Time{}, err
	}
	if kept := *of(&made).tried; !kept.IsZero() {
		now, err := look(ctx, o.order.App.ID)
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
	if _, err := systemd.Control(limited, "start", service(o.order.App.ID)); err != nil {
		if ctx.Err() != nil {
			return time.Time{}, context.Cause(ctx) // systemd goes on with the attempt
		}
		// Only the first attempt failed, or systemd did not say in time how it ended. So what
		// systemd says of the app decides. If nothing keeps it from starting the app, and it does
		// not, it never got the order. That it says that the app failed is from the last stop, if
		// the app did not end with 0 then: it never gives up on an app that it started.
		slog.Warn("an app did not start at once", "app", o.order.App.ID, "error", err)
		now, err := look(ctx, o.order.App.ID)
		if err != nil {
			return time.Time{}, err
		}
		if now.phase == ended && now.isLoaded {
			return time.Time{}, doesNotStart(o.order.App.ID)
		}
	}
	return o.triedAt(of)
}

// checkUntilReady waits until an app is ready, unless it became so before the operation was
// interrupted, and writes that down.
func (o *operation) checkUntilReady(ctx context.Context, timeout string) error {
	if err := o.notes.Begin(app.Checking); err != nil {
		return err
	}
	made, err := o.notes.Made()
	if err != nil || made.Stays {
		return err
	}
	if err := o.findFirstAttempt(ctx, given); err != nil {
		return err
	}
	since, err := o.triedAt(given)
	if err != nil {
		return err
	}
	if err := o.waitUntilReady(ctx, timeout, since); err != nil {
		return err
	}
	return o.staysFromNowOn()
}

// staysFromNowOn writes Made.Stays down.
func (o *operation) staysFromNowOn() error {
	return o.notes.Keep(func(m *Made) { m.Stays = true })
}

// triedAt returns when the first attempt to start a container ended, which is now if the
// operation has no time of it yet.
func (o *operation) triedAt(of func(*Made) firstAttempt) (time.Time, error) {
	made, err := o.notes.Made()
	if err != nil {
		return time.Time{}, err
	}
	if kept := *of(&made).tried; !kept.IsZero() {
		return kept, nil
	}
	now := time.Now()
	if err := o.notes.Keep(func(m *Made) { *of(m).tried = now }); err != nil {
		return time.Time{}, err
	}
	return now, nil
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
