// Package app is what the server and its agents both say about an app: its
// configuration, what the server asks of the agent in an operation, and what the
// agent answers. It decides nothing, and knows neither the data of the server nor
// Podman.
package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

// Document is the whole configuration of an app: what a person chose, and nothing
// that Nori found out. It has a closed set of options (ADR 0012). The API takes and
// shows it, the server keeps it and the agent receives it, all in this format.
//
// A new option is a field here with its rule in Check, a line in the unit that the
// podman package writes, and a flag of nori app create.
type Document struct {
	// Job never changes for an app.
	Job   bool   `json:"job,omitempty" doc:"Whether the app is a job, which runs once and ends, such as a migration. It runs when it is created and when someone asks for it, for as long as it takes, and never by itself again. It cannot change, and a job takes none of health_check, ready_timeout and stay_after_failure"`
	Image string `json:"image" maxLength:"1024" doc:"Image of the app, written as for Docker, such as nginx:1.29 or ghcr.io/owner/site:2. Without a registry it is of Docker Hub, and without a tag it is latest"`
	// Variables are as a person wrote them. Environment says what the app receives.
	Variables map[string]string `json:"variables,omitempty" maxProperties:"1000" doc:"Variables that the app receives, by name. A name has up to 255 letters, digits, _, . and -, and starts with a letter or _. The app receives each value exactly as it is here, except that $${ becomes ${. Any other ${ is refused, because it is kept for secrets. A variable has at most 128 KiB, with its name, and all of them have at most 1 MiB together"`
	Ports     []Port            `json:"ports,omitempty" maxItems:"100" doc:"Ports of the container that are also open on 127.0.0.1 of the machine, and on no other address"`
	// Volumes can be more than one in different folders, also the same one twice.
	Volumes []UsedVolume `json:"volumes,omitempty" doc:"Volumes of the project that the app uses, each one in a folder of its own. A volume outlives the app, and other apps of the project on the same machine can use it too"`
	// HealthCheck is nil if nobody chose anything about it.
	HealthCheck *HealthCheck `json:"health_check,omitempty" doc:"How the machine finds out whether the app works. Without it, the app has the health check of its image, if Podman finds one there"`
	// ReadyTimeout is as a person wrote it. ReadyTime reads it.
	ReadyTimeout string `json:"ready_timeout,omitempty" minLength:"1" maxLength:"64" doc:"How long the app has to become ready, such as 5m, from 10 seconds to 1 day. It counts from the first attempt to start the container, with the attempts that fail. Without it, 2 minutes"`
	// Dependencies are the apps for which this one waits before it starts.
	Dependencies     []Dependency `json:"dependencies,omitempty" maxItems:"100" doc:"Other apps of the project, on the same machine, for which this one waits each time that Nori starts it. They cannot depend on this one, not even through others. When the machine starts, it starts them first, and does not wait for more than that"`
	StayAfterFailure bool         `json:"stay_after_failure,omitempty" doc:"Whether the app stays at a new revision that does not become ready, and its machine goes on trying it. Otherwise, Nori goes back to the revision from before by itself"`
}

// InvalidError says what is wrong with an option of a document. It never has the
// value of the option.
type InvalidError struct {
	Option string // as the document names it
	Reason error
}

func (e InvalidError) Error() string { return fmt.Sprintf("%s: %s", e.Option, e.Reason) }

func (e InvalidError) Unwrap() error { return e.Reason }

// Check returns an InvalidError if the document has an option that no app can have.
// The server checks a document before it keeps it, and the agent checks it again,
// because it trusts nothing that the server says.
func (d Document) Check() error {
	if _, err := FullImage(d.Image); err != nil {
		return InvalidError{"image", err}
	}
	if _, err := d.Environment(); err != nil {
		return err
	}
	if d.HealthCheck != nil {
		if err := d.HealthCheck.check(); err != nil {
			return err
		}
	}
	if _, err := ReadyTime(d.ReadyTimeout); err != nil {
		return InvalidError{"ready_timeout", err}
	}
	if err := d.checkJob(); err != nil {
		return err
	}
	if err := d.CheckPorts(); err != nil {
		return err
	}
	if err := CheckVolumes(d.Volumes); err != nil {
		return err
	}
	return checkDependencies(d.Dependencies)
}

var (
	errJobIsNeverReady = errors.New("a job never becomes ready: it runs until it ends, however long that takes")
	errJobIsNotUndone  = errors.New("a job that does not end well is never undone, so there is nothing to choose")
)

// checkJob returns an InvalidError if the document is of a job and has an option that
// means nothing for one.
func (d Document) checkJob() error {
	switch {
	case !d.Job:
		return nil
	case d.HealthCheck != nil:
		return InvalidError{"health_check", errJobIsNeverReady}
	case d.ReadyTimeout != "":
		return InvalidError{"ready_timeout", errJobIsNeverReady}
	case d.StayAfterFailure:
		return InvalidError{"stay_after_failure", errJobIsNotUndone}
	default:
		return nil
	}
}

// Is reports whether two documents say the same, however they were written.
func (d Document) Is(other Document) bool {
	one, err := json.Marshal(d)
	if err != nil {
		return false
	}
	another, err := json.Marshal(other)
	return err == nil && bytes.Equal(one, another)
}

var errNotImage = errors.New("it is not the name of an image, such as nginx:1.29 or ghcr.io/owner/site:2, in lowercase except for the tag")

// FullImage completes the name of an image as Docker does: nginx is
// docker.io/library/nginx:latest. A name with a digest loses its tag, which the
// digest makes useless.
func FullImage(name string) (string, error) {
	named, err := reference.ParseDockerRef(name)
	if err != nil {
		return "", errNotImage // the one of the library can have the name
	}
	return named.String(), nil
}

// IsSameImage reports whether two names mean the same image, such as nginx and
// docker.io/library/nginx:latest. A tag can move, so they can still mean two versions
// at two moments.
func IsSameImage(a, b string) bool {
	first, err := FullImage(a)
	if err != nil {
		return false
	}
	second, err := FullImage(b)
	return err == nil && first == second
}

// IsExact reports whether a name is one that ExactImage returns.
func IsExact(name string) bool {
	named, err := reference.ParseDockerRef(name)
	if err != nil || named.String() != name {
		return false
	}
	_, hasDigest := named.(reference.Canonical)
	return hasDigest
}

// ExactImage names the version of an image that has a digest. Its tag can move to
// another version, and the digest never does.
func ExactImage(name, versionDigest string) (string, error) {
	named, err := reference.ParseDockerRef(name)
	if err != nil {
		return "", errNotImage
	}
	version, err := digest.Parse(versionDigest)
	if err != nil {
		return "", errors.New("the image has no valid digest")
	}
	exact, err := reference.WithDigest(reference.TrimNamed(named), version)
	if err != nil {
		return "", err
	}
	return exact.String(), nil
}
