package app

import (
	"errors"
	"strings"

	"github.com/distribution/reference"
)

// RegistryOf returns the registry that has an image, as the name of the image says
// it: nginx is in docker.io, and ghcr.io/owner/site in ghcr.io.
func RegistryOf(image string) (string, error) {
	named, err := reference.ParseDockerRef(image)
	if err != nil {
		return "", errNotImage
	}
	return strings.ToLower(reference.Domain(named)), nil // as every host name
}

// CheckRegistry returns why a text does not name a registry as RegistryOf does, if
// it does not. The credential of anything else would never be used.
func CheckRegistry(name string) error {
	registry, err := RegistryOf(name + "/image")
	if err != nil || registry != name {
		return errors.New("it is not a registry, such as docker.io, ghcr.io or registry.example.com:5000, in lowercase and without https:// or a path")
	}
	return nil
}
