package app

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// Action is what an operation does to an app.
type Action string

// The actions. A new one is a constant here, a case in each switch over the
// actions, and a method of the project package that starts it.
const (
	Create Action = "create"
)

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
	Operation string   `json:"operation"` // its ID
	Action    Action   `json:"action"`
	App       App      `json:"app"`
	Document  Document `json:"document"`
}

var idPattern = regexp.MustCompile("^[a-z2-7]{12}$")

// IsID reports whether a text can be the ID of something that the server created.
// It is safe in the name of a file, of a container and of a unit.
func IsID(text string) bool { return idPattern.MatchString(text) }

// Step is a part of an operation that takes time, for whoever follows it.
type Step string

// The steps.
const (
	Downloading Step = "downloading"
	Starting    Step = "starting"
	Checking    Step = "checking"
)

// Replaces reports whether an operation that begins the step changes what runs, so that
// it cannot be cancelled anymore. A step that is not known counts as one that does.
func (s Step) Replaces() bool { return s != Downloading }

// Result is how an operation ended, or that it did not.
type Result string

// The results. An agent says only Succeeded, Failed or Cancelled. The server finds the
// others.
const (
	Running   Result = "running"
	Succeeded Result = "succeeded"
	Failed    Result = "failed"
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
	Result Result `json:"result"`           // Succeeded, Failed or Cancelled
	Reason string `json:"reason,omitempty"` // for a person, if it failed
	// Applied says that the app has the configuration of the order from now on, also
	// if it does not work with it. Otherwise, the machine is as it was before.
	Applied bool   `json:"applied"`
	Image   string `json:"image,omitempty"` // exact version that the app has, if it was applied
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
		case Downloading, Starting, Checking:
		default:
			return errors.New("the operation has a step that nobody knows")
		}
	}
	if p.Outcome == nil {
		return nil
	}
	switch p.Outcome.Result {
	case Succeeded, Failed:
	case Cancelled:
		if p.Outcome.Applied {
			return errors.New("the operation was cancelled, and changed the app")
		}
	default:
		return errors.New("the operation ended with a result that no operation ends with")
	}
	if p.Outcome.Result == Succeeded && !p.Outcome.Applied {
		return errors.New("the operation succeeded, and did nothing")
	}
	if Printable(p.Outcome.Reason) != p.Outcome.Reason {
		return errors.New("the reason of the result is not safe to show")
	}
	if !p.Outcome.Applied {
		return nil
	}
	if full, err := FullImage(p.Outcome.Image); err != nil || full != p.Outcome.Image {
		return errors.New("the operation ended without the exact version of the image")
	}
	return nil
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
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopped  State = "stopped"
	StateFailed   State = "failed"
	StateUnknown  State = "unknown"
)

// States says which apps of a machine are StateStarting or StateRunning, by their
// ID. The others ended, and the server knows whether someone wanted that.
type States map[string]State

// Check returns why the states are not safe to show, if they are not.
func (s States) Check() error {
	for id, state := range s {
		if !IsID(id) || state != StateStarting && state != StateRunning {
			return errors.New("the machine has an app in a state that nobody knows")
		}
	}
	return nil
}
