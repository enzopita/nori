package podman

import (
	"context"
	"errors"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Notes are where an operation writes down how far it is, before it goes on. If Nori
// stops in the middle, the operation goes on from there when it begins again.
type Notes interface {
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
	// Stuck says to whoever looks at the operation why it does not go on now, until it writes
	// something new down. It returns since when the operation does not.
	Stuck(reason string) time.Time
	// GoesOn takes back what Stuck said, although the operation has nothing new to write down.
	GoesOn()
	// Stopped is closed once someone stops the job that the operation runs, or cancels the
	// import that it is a part of, so that it has to start nothing else.
	Stopped() <-chan struct{}
	// Credential waits for the credential of the registry that the server sends once the
	// operation began to download, as app.Confidential says. It returns nil if the project has
	// none anymore, and fails if ctx ends first.
	Credential(ctx context.Context) (*app.RegistryCredential, error)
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
	// Installed says that systemd read the unit that the operation gives to an app, which is
	// not a job. The operation stops the container from before only after that.
	Installed bool `json:"installed,omitempty"`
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
	// job again from then on. BeganAgain and BootAgain are the same for the container that a
	// change goes back to.
	Began      time.Time `json:"began,omitzero"`
	Boot       string    `json:"boot,omitempty"`
	BeganAgain time.Time `json:"began_again,omitzero"`
	BootAgain  string    `json:"boot_again,omitempty"`
	// Tried is when the first attempt to start the container of an app that is not a job
	// ended, or when Nori did not wait for that any longer. TriedAgain is the same for the one
	// that a change goes back to. From then on, systemd starts it again if it ends. The time
	// that the app has to become ready counts from there, however often the operation is
	// interrupted. If an interruption leaves nobody who knows when the attempt ended, each one
	// is when it began.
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

// isPrepared reports whether all that the container needs is ready, so that the operation goes
// on with the image that it has.
func (m Made) isPrepared() bool { return m.Image != "" }

// isUnderway reports whether the operation did all that comes before it changes something that
// the app has or runs.
func (m Made) isUnderway() bool { return m.isPrepared() || m.CanStart }

// canHaveStopped reports whether the operation of an order can have stopped an app, and does
// not give it back what it had if it fails now.
func (m Made) canHaveStopped(order app.Order) bool {
	if order.Action == app.Restart { // which gives the app no unit
		return m.CanStart
	}
	return m.Installed && (m.Failure != "" || !m.canGoBack(order))
}

// gaveContainer reports whether the app got another container from the operation, which
// ended, either the one that it applied or, going back, another one like the one from before.
// Otherwise, the one from before can still run, as someone changed it meanwhile.
func (m Made) gaveContainer(applied bool) bool {
	return applied && !m.Began.IsZero() || m.Replaced && m.Restored
}

// canGoBack reports whether a change can still give its app the unit from before.
func (m Made) canGoBack(order app.Order) bool {
	staysAnyway := m.Replaced && order.Document != nil && order.Document.StayAfterFailure
	return m.Unit != "" && !m.Stays && !staysAnyway
}

// withImage returns an outcome that also says what the server records of the image.
func (m Made) withImage(outcome app.Outcome) app.Outcome {
	outcome.Image, outcome.DataFolders, outcome.ImageHasCheck = m.Image, m.DataFolders, m.ImageHasCheck
	return outcome
}

// ErrNeverStarted means that someone stopped a job, or cancelled the import that an app is
// a part of, before its container started.
var ErrNeverStarted error = answerError{errors.New("someone stopped it before it began")}
