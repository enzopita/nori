package app

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// Action is what an operation does to an app or to a volume.
type Action string

// The actions. A new one is a constant here, a case in each switch over the
// actions, and a method of the project package that starts it.
const (
	Create       Action = "create"
	DeleteVolume Action = "delete-volume"
)

// Downloads reports whether the action downloads the image of the app. Only then does
// the machine need the credential of the registry.
func (a Action) Downloads() bool { return a == Create }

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
	App       App       `json:"app"`                // for DeleteVolume, only its project
	Document  *Document `json:"document,omitempty"` // only for Create
	Volumes   []Mount   `json:"volumes,omitempty"`  // the ones that the app has, in every folder that the server knows
	Volume    string    `json:"volume,omitempty"`   // ID of the one that DeleteVolume deletes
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
	Starting    Step = "starting"
	Checking    Step = "checking"
	Deleting    Step = "deleting"
)

// Result is how an operation ended, or that it did not.
type Result string

// The results.
const (
	Running   Result = "running"
	Succeeded Result = "succeeded"
	Failed    Result = "failed"
)

// Outcome is how the part of an agent in an operation ended.
type Outcome struct {
	Result Result `json:"result"`           // Succeeded or Failed
	Reason string `json:"reason,omitempty"` // for a person, if it failed
	// Applied says that the machine is as the order says from now on, also if the app
	// does not work. Otherwise, the machine is as it was before.
	Applied bool   `json:"applied"`
	Image   string `json:"image,omitempty"` // exact version that the app has, if the order gave it one
	// DataFolders are the ones where the image keeps data, and where the order had no
	// volume. The agent created the DataVolume of each one, if the order was applied.
	DataFolders []string `json:"data_folders,omitempty"`
}

// Progress is how far an agent is with an operation.
type Progress struct {
	Steps   []Step   `json:"steps"`             // the ones that began, in order
	Outcome *Outcome `json:"outcome,omitempty"` // nil while the operation runs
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
		case Downloading, Starting, Checking, Deleting:
		default:
			return errors.New("the operation has a step that nobody knows")
		}
	}
	if p.Outcome == nil {
		return nil
	}
	if p.Outcome.Result != Succeeded && p.Outcome.Result != Failed {
		return errors.New("the operation ended with a result that no operation ends with")
	}
	if p.Outcome.Result == Succeeded && !p.Outcome.Applied {
		return errors.New("the operation succeeded, and did nothing")
	}
	if Printable(p.Outcome.Reason) != p.Outcome.Reason {
		return errors.New("the reason of the result is not safe to show")
	}
	if p.Outcome.Image == "" {
		return nil
	}
	if full, err := FullImage(p.Outcome.Image); err != nil || full != p.Outcome.Image {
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
