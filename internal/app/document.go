// Package app is what the server and its agents both say about an app: its
// configuration, what the server asks of the agent in an operation, and what the
// agent answers. It decides nothing, and knows neither the data of the server nor
// Podman.
package app

import (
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
	Image string `json:"image" maxLength:"1024" doc:"Image of the app, written as for Docker, such as nginx:1.29 or ghcr.io/owner/site:2. Without a registry it is of Docker Hub, and without a tag it is latest"`
	// Variables are as a person wrote them. Environment says what the app receives.
	Variables map[string]string `json:"variables,omitempty" maxProperties:"1000" doc:"Variables that the app receives, by name. A name has up to 255 letters, digits, _, . and -, and starts with a letter or _. The app receives each value exactly as it is here, except that $${ becomes ${. Any other ${ is refused, because it is kept for secrets. A variable has at most 128 KiB, with its name, and all of them have at most 1 MiB together"`
	// Volumes can be more than one in different folders, also the same one twice.
	Volumes []UsedVolume `json:"volumes,omitempty" doc:"Volumes of the project that the app uses, each one in a folder of its own. A volume outlives the app, and other apps of the project on the same machine can use it too"`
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
	return checkVolumes(d.Volumes)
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
