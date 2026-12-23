package app

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// Action is what an operation does to an app, to a volume or to a project.
type Action string

// The actions. A new one is a constant here, a case in each switch over the
// actions, and a method of the project package that starts it.
const (
	Create       Action = "create"
	Change       Action = "change"
	Start        Action = "start"
	Stop         Action = "stop"
	Restart      Action = "restart"
	Run          Action = "run" // only of a job
	Remove       Action = "remove"
	DeleteVolume Action = "delete-volume"
	// RemoveProject removes all that a project has on the machine.
	RemoveProject Action = "remove-project"
	// Import creates a project with all of its apps. No machine gets it: its parts are a
	// Download, and then a Create for each app.
	Import Action = "import"
	// Download downloads the images of an import, and changes nothing else.
	Download Action = "download"
)

// Downloads reports whether the action downloads the image of an app. Only then does
// the machine need the credential of the registry.
func (a Action) Downloads() bool { return a == Create || a == Change }

// Project is what a machine needs to know of the project of an app.
type Project struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IDRange int    `json:"id_range"`
}

// App says which app an order is about.
type App struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Project Project `json:"project"`
}

// FullName is how a person writes the name of the app, such as blog/web.
func (a App) FullName() string { return FullName(a.Project.Name, a.Name) }

// FullName joins the names of a project and of one of its apps, such as blog/web.
func FullName(project, name string) string { return project + "/" + name }

// Order is what the server asks of an agent in an operation.
type Order struct {
	Operation string    `json:"operation"` // its ID
	Action    Action    `json:"action"`
	App       App       `json:"app"`                // for DeleteVolume, RemoveProject and Download, only its project
	Document  *Document `json:"document,omitempty"` // only for Create and Change
	Volumes   []Mount   `json:"volumes,omitempty"`  // the ones that the app has, in every folder that the server knows
	Volume    string    `json:"volume,omitempty"`   // ID of the one that DeleteVolume deletes
	// Apps are the IDs of the apps that the server knows of the project, on the machine
	// that removes it. The machine can have others, that the server does not know.
	Apps []string `json:"apps,omitempty"`
	// DeleteVolumes says that a person confirmed that RemoveProject deletes the volumes of
	// the project. It is not done on a machine that has some otherwise.
	DeleteVolumes bool `json:"delete_volumes,omitempty"`
	// Image is the exact version that the app has. It is only for Change, and only if
	// the document names the same image as before, so that the app keeps the version. For
	// a Create of an import, it is the one that the import downloaded.
	Image string `json:"image,omitempty"`
	// Images are the complete names of the ones that Download downloads.
	Images []string `json:"images,omitempty"`
	// Import is the ID of the import that a Create is a part of, or empty. Such an app is
	// also created if one that it depends on does not get where the document says, or if
	// someone cancels the import before the app starts. Then it is not started.
	Import string `json:"import,omitempty"`
	// Stopped says that nobody wants the app to run, or that the job does not run now. It
	// is only for Change, which then starts nothing.
	Stopped bool `json:"stopped,omitempty"`
	// Run is the number of the time that the job runs because of the order, or 0 if no job
	// does. Among the ones of a job, a later one has a higher number.
	Run int64 `json:"run,omitempty"`
	// ReadyTimeout is how long the revision that the app has now has to become ready, as
	// its document has it. It is only for Start and Restart, and for Change, which can go
	// back to that revision.
	ReadyTimeout string `json:"ready_timeout,omitempty"`
	// Dependencies are the apps for which this one waits before it starts, in the order
	// of the document that it gets or has. It is only for the actions that start an app.
	Dependencies []Awaited `json:"dependencies,omitempty"`
}

// idLength is how many characters an ID has.
const idLength = 12

var idPattern = regexp.MustCompile("^[a-z2-7]{12}$")

// IsID reports whether a text can be the ID of something that the server created.
// It is safe in the name of a file, of a container and of a unit.
func IsID(text string) bool { return idPattern.MatchString(text) }

// Step is a part of an operation that takes time, for whoever follows it.
type Step string

// The steps.
const (
	Downloading Step = "downloading"
	Waiting     Step = "waiting" // for the apps that this one depends on
	Stopping    Step = "stopping"
	Starting    Step = "starting"
	Checking    Step = "checking"
	RunningJob  Step = "running" // until it ends, however long that takes
	GoingBack   Step = "going-back"
	Deleting    Step = "deleting"
)

// Replaces reports whether an operation that begins the step changes what runs, so that
// it cannot be cancelled anymore. Until then, the app is as it was. A step that is not
// known counts as one that does.
func (s Step) Replaces() bool { return s != Downloading && s != Waiting }

// Result is how an operation ended, or that it did not.
type Result string

// The results. An agent says only Succeeded, Undone, Failed or Cancelled. The server finds the
// others.
const (
	Running   Result = "running"
	Succeeded Result = "succeeded"
	// Undone means that the app did not become ready after a change, and that it is as
	// it was before, and ready.
	Undone Result = "undone"
	Failed Result = "failed"
	// Cancelled means that someone cancelled the operation before it changed what runs,
	// so everything is as it was before.
	Cancelled Result = "cancelled"
	// Unknown is while the server let the machine begin, and cannot ask it how the
	// operation goes. It is not an end, and the server never keeps it.
	Unknown Result = "unknown"
	// Abandoned means that nobody will ever know what the machine did.
	Abandoned Result = "abandoned"
)

// Outcome is how the part of an agent in an operation ended.
type Outcome struct {
	Result Result `json:"result"`           // Succeeded, Undone, Failed or Cancelled
	Reason string `json:"reason,omitempty"` // for a person, if it failed or was undone
	// Applied says that the app is as the order says from now on, also if it does not
	// work like that, or that the volume is gone. Otherwise, what a person wanted before
	// still holds.
	Applied bool   `json:"applied"`
	Image   string `json:"image,omitempty"` // exact version that the app has, if Create or Change was applied
	// KeepsVolumes says that the volumes that the operation created are on the machine
	// although it was not applied, because the app had them for a while. They can have
	// data. If it was applied, they are always there.
	KeepsVolumes bool `json:"keeps_volumes,omitempty"`
	// DataFolders are the ones where the image keeps data, and where the order had no
	// volume. The agent created the DataVolume of each one, if the volumes are there.
	DataFolders []string `json:"data_folders,omitempty"`
	// ImageHasCheck says whether the image has a health check, if Create or Change was
	// applied.
	ImageHasCheck bool `json:"image_has_check,omitempty"`
	// Images are the exact versions of the ones that Download downloaded, by the names
	// that the order has.
	Images map[string]string `json:"images,omitempty"`
}

// Progress is how far an agent is with an operation.
type Progress struct {
	Steps   []Step   `json:"steps"`             // the ones that began, in order
	Outcome *Outcome `json:"outcome,omitempty"` // nil while the operation runs
}

// ErrUnknownOperation means that an agent has no record of an operation, or that the
// operation was closed without a result. It never proves that nothing happened.
var ErrUnknownOperation = errors.New("the agent has no record of this operation")

// Kept are the operations that an agent has, by their ID, without the ones that the
// server closed. Each one says whether the agent wrote down that it can begin.
type Kept map[string]bool

// Check returns why the operations are not safe to use, if they are not.
func (k Kept) Check() error {
	for id := range k {
		if !IsID(id) {
			return errors.New("the machine has an operation with an ID that no server creates")
		}
	}
	return nil
}

// maxSteps is far more than any operation has.
const maxSteps = 1000

// Check returns why the progress is not safe to keep and to show, if it is not.
// Someone else can control the machine that sent it.
func (p Progress) Check() error {
	if len(p.Steps) > maxSteps {
		return errors.New("the operation has too many steps")
	}
	for _, step := range p.Steps {
		switch step {
		case Downloading, Waiting, Stopping, Starting, Checking, RunningJob, GoingBack, Deleting:
		default:
			return errors.New("the operation has a step that nobody knows")
		}
	}
	if p.Outcome == nil {
		return nil
	}
	switch p.Outcome.Result {
	case Succeeded:
		if !p.Outcome.Applied {
			return errors.New("the operation succeeded, and did nothing")
		}
	case Undone:
		if p.Outcome.Applied {
			return errors.New("the operation was undone, and changed the app")
		}
	case Cancelled, Failed:
	default:
		return errors.New("the operation ended with a result that no operation ends with")
	}
	if Printable(p.Outcome.Reason) != p.Outcome.Reason {
		return errors.New("the reason of the result is not safe to show")
	}
	for _, image := range p.Outcome.Images {
		if !IsExact(image) {
			return errors.New("the machine downloaded an image that is not an exact version")
		}
	}
	if p.Outcome.Image == "" {
		return nil
	}
	if !IsExact(p.Outcome.Image) {
		return errors.New("the operation ended with an image that is not an exact version")
	}
	return checkDataFolders(p.Outcome.DataFolders)
}

// maxReason is how many characters the reason of a result can have.
const maxReason = 1000

// Printable makes a text that a program wrote safe to keep as the reason of a
// result and to show in a terminal: one line, not too long.
func Printable(text string) string {
	line := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return unicode.ReplacementChar
		default:
			return r
		}
	}, strings.TrimSpace(text))
	if characters := []rune(line); len(characters) > maxReason {
		return string(characters[:maxReason-1]) + "…"
	}
	return line
}

// State is what happens to an app at this moment.
type State string

// The states. Only a machine knows whether an app runs, so the server asks it each
// time that someone wants to know.
const (
	StateStarting   State = "starting"
	StateRunning    State = "running" // if the app has no health check
	StateHealthy    State = "healthy"
	StateUnhealthy  State = "unhealthy"
	StateRestarting State = "restarting"
	StateStopped    State = "stopped"
	StateFinished   State = "finished" // a job that ended well the last time that it ran
	StateFailed     State = "failed"
	StateUnknown    State = "unknown"
)

// Status is what a machine says of an app: StateStarting, StateRunning, StateHealthy,
// StateUnhealthy or StateRestarting.
type Status struct {
	State State `json:"state"`
	// Failures is how many times the app ended by itself since someone started it, or
	// since it ran for long enough for the machine to forget the ones before.
	Failures int `json:"failures,omitempty"`
}

// Statuses says what happens to each app of a machine that did not end for good, by
// its ID. The server knows whether someone wanted that of the others.
type Statuses map[string]Status

// Check returns why the statuses are not safe to show, if they are not.
func (s Statuses) Check() error {
	for id, status := range s {
		switch status.State {
		case StateStarting, StateRunning, StateHealthy, StateUnhealthy, StateRestarting:
		default:
			return errors.New("the machine has an app in a state that nobody knows")
		}
		if !IsID(id) || status.Failures < 0 {
			return errors.New("the machine says something of an app that cannot be")
		}
	}
	return nil
}
