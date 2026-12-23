package app

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Unit says how Nori left the unit of an app on its machine, which is what systemd runs
// the app from. The server records it, so that a machine that was restored, or that
// someone changed, cannot take what it has now for what Nori did.
type Unit struct {
	// Digest is the SHA-256 of the unit without what makes the app start with the
	// machine. It is empty if nobody knows, and then no unit has it.
	Digest string `json:"digest,omitempty"`
	// Starts says that the app starts with the machine. It has to run now too, because
	// Nori always changes both together.
	Starts bool `json:"starts"`
}

var digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")

// Check returns why no machine can have left the unit like this, if none can.
func (u Unit) Check() error {
	if !digestPattern.MatchString(u.Digest) {
		return errors.New("the unit of the app has no valid digest")
	}
	return nil
}

// Recorded are the units of the apps of a machine as the server recorded them, by the
// ID of the app. It has only the ones without an operation, which changes them.
type Recorded map[string]Unit

// Check returns why the units are not ones that a server recorded, if they are not.
func (r Recorded) Check() error {
	for id, unit := range r {
		if !IsID(id) {
			return errors.New("the server asked about an app with an ID that it does not create")
		}
		if unit.Digest == "" {
			continue
		}
		if err := unit.Check(); err != nil {
			return err
		}
	}
	return nil
}

// Drift is one way in which an app is not as Nori recorded it. Someone changed it outside
// Nori, or an operation did more or less than the server knows, because it was abandoned.
type Drift struct {
	Kind DriftKind `json:"kind"`
	// File is the path of the file on the machine, if the difference is in one.
	File string `json:"file,omitempty"`
	// Options are the names of what is different, as systemd or Podman calls them, or where
	// the app has a config file. They never have a value: someone can have written a password
	// there.
	Options []string `json:"options,omitempty"`
}

// DriftKind says what is different.
type DriftKind string

// The kinds. A new one is a constant here, with its text in String and its case in
// Check, and a value of the enum in the api package.
const (
	UnitMissing      DriftKind = "unit-missing"
	UnitChanged      DriftKind = "unit-changed"
	ContainerChanged DriftKind = "container-changed"
	NotRunning       DriftKind = "stopped" // although it should run
	NotStopped       DriftKind = "started" // although it should not run
	FileMissing      DriftKind = "file-missing"
	FileChanged      DriftKind = "file-changed"
)

// String says what is different, for a person.
func (d Drift) String() string {
	var text string
	switch d.Kind {
	case UnitMissing:
		return "its unit file is gone: " + d.File
	case UnitChanged:
		text = "its unit file is not as Nori recorded it: " + d.File
	case FileMissing:
		text = "a config file of it is gone: " + d.File
	case FileChanged:
		text = "a config file of it is not as Nori left it: " + d.File
	case ContainerChanged:
		text = "its container is not as its revision says"
	case NotRunning:
		return "it is stopped, and Nori recorded that it should run"
	case NotStopped:
		return "it runs, and Nori recorded that it should be stopped"
	default:
		text = "it is not as Nori recorded it" // only a newer version knows how
	}
	if len(d.Options) > 0 {
		text += fmt.Sprintf(" (%s)", strings.Join(d.Options, ", "))
	}
	return text
}

// ErrDrift means that an app is not as Nori recorded it. A DriftError says how.
var ErrDrift = errors.New("the app is not as Nori recorded it, so nothing changed")

// DriftError is ErrDrift with what is different.
type DriftError struct{ Drift []Drift }

func (e DriftError) Error() string {
	texts := make([]string, 0, len(e.Drift))
	for _, d := range e.Drift {
		texts = append(texts, d.String())
	}
	return ErrDrift.Error() + ": " + strings.Join(texts, "; ")
}

func (DriftError) Unwrap() error { return ErrDrift }

const (
	// maxOptions is how many options a difference names.
	maxOptions = 20
	// maxOption is how many characters the name of one can have.
	maxOption = 200
	// maxUnitPath is how many bytes the path of a file can have on Linux.
	maxUnitPath = 4096
)

// MaxDrift is how many differences a machine says of one app.
const MaxDrift = 100

// OptionName returns a text as the name of what is different, for a person. It cuts one
// that is too long.
func OptionName(text string) string { return printable(text, maxOption) }

// ShortOptions returns the names that a difference can have out of all of them, which
// are in order. If there are too many, it takes the names of variables out first.
func ShortOptions(names []string) []string {
	if len(names) <= maxOptions {
		return names
	}
	var short []string
	for _, name := range names {
		option, _, _ := strings.Cut(name, " ")
		if len(short) == 0 || short[len(short)-1] != option {
			short = append(short, option)
		}
	}
	if len(short) > maxOptions {
		short = append(short[:maxOptions-1], "others")
	}
	return short
}

// checkDrift returns why some differences are not safe to show, if they are not.
func checkDrift(drift []Drift) error {
	if len(drift) > MaxDrift {
		return errors.New("the machine says too much of what is different in an app")
	}
	for _, d := range drift {
		switch d.Kind {
		case UnitMissing, UnitChanged, ContainerChanged, NotRunning, NotStopped, FileMissing, FileChanged:
		default:
			return errors.New("the machine says that an app is different in a way that nobody knows")
		}
		if len(d.File) > maxUnitPath || !isPrintable(d.File) || len(d.Options) > maxOptions {
			return errors.New("the machine says what is different in an app in a way that is not safe to show")
		}
		for _, option := range d.Options {
			if option == "" || utf8.RuneCountInString(option) > maxOption || !isPrintable(option) {
				return errors.New("the machine names something of an app that is not safe to show")
			}
		}
	}
	return nil
}
