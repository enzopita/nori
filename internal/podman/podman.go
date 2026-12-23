// Package podman is the only one that knows Podman, Quadlet and how systemd runs
// containers. The rest of the agent speaks of machines and containers.
package podman

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

// Describe returns what the server shows of this machine.
func Describe(ctx context.Context) (api.MachineDescription, error) {
	version, err := Version(ctx)
	if err != nil {
		return api.MachineDescription{}, err
	}
	description := api.MachineDescription{Architecture: runtime.GOARCH, PodmanVersion: api.PodmanVersion(version)}
	if err := description.Check(); err != nil {
		return api.MachineDescription{}, err
	}
	return description, nil
}

// listedContainer is what Podman says of a container when it lists them.
type listedContainer struct {
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Created int64             `json:"Created"` // seconds since 1970
	Labels  map[string]string `json:"Labels"`
	Ports   []publishedPort   `json:"Ports"`
	// Networks are the names of the ones that the container is in.
	Networks []string `json:"Networks"`
}

// name is the only one that Podman gives to the container.
func (c listedContainer) name() string { return c.Names[0] }

// appID returns the ID of the app that the container belongs to, or nothing if Nori
// did not create it. A label alone proves nothing, because anyone can copy it.
func (c listedContainer) appID() string {
	id := c.Labels[appLabel]
	if !app.IsID(id) || c.name() != containerName(id) {
		return ""
	}
	return id
}

// listContainers returns every container that Podman shows to the user who runs the
// agent, including the stopped ones. Each one has a name.
func listContainers(ctx context.Context) ([]listedContainer, error) {
	var listed []listedContainer
	err := answeredSoon(ctx, func(ctx context.Context) error {
		return list(ctx, &listed, "ps", "--all", "--format", "json")
	})
	if err != nil {
		return nil, ListingError{CauseOf(ctx, err), err}
	}
	for _, container := range listed {
		if len(container.Names) == 0 {
			return nil, errors.New("one of the containers that Podman listed has no name")
		}
	}
	return listed, nil
}

// Containers describes every container that Podman shows to the user who runs the
// agent, including the stopped ones.
func Containers(ctx context.Context) ([]api.ContainerDescription, error) {
	listed, err := listContainers(ctx)
	if err != nil {
		return nil, err
	}
	found := make([]api.ContainerDescription, 0, len(listed))
	for _, container := range listed {
		found = append(found, api.ContainerDescription{
			Name:      app.Printable(container.name()),
			Image:     app.Printable(container.Image),
			State:     container.State,
			CreatedAt: time.Unix(container.Created, 0).UTC(),
			AppID:     container.appID(),
		})
	}
	return found, nil
}

// run runs a command of Podman and returns what it printed. If ctx ends
// first, it stops the command. Podman without root runs in a second process,
// which ends only if the first one can pass the signal on, and which would
// otherwise keep the output open.
func run(ctx context.Context, args ...string) ([]byte, error) { return runWith(ctx, nil, nil, args...) }

// runWith does what run does, and gives something to read to Podman, which may be a
// secret, and some open files, as the descriptors from 3 on.
func runWith(ctx context.Context, input io.Reader, files []*os.File, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "podman", args...) //nolint:gosec // G204: only this package chooses the arguments
	command.Stdin = input
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = time.Second
	command.ExtraFiles = files
	output, err := command.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && len(exit.Stderr) > 0 {
		return nil, commandError{exit, string(bytes.TrimSpace(exit.Stderr))}
	}
	if err != nil {
		return nil, err
	}
	return output, nil
}

// commandError is how a command of Podman ended that failed.
type commandError struct {
	exit *exec.ExitError
	said string // what it wrote as its errors, which can be the words of anyone
}

func (e commandError) Error() string { return e.exit.Error() + ": " + e.said }

func (e commandError) Unwrap() error { return e.exit }

// VersionError means that Podman is installed and did not say its version.
type VersionError struct {
	Cause ListingCause // the reason for which it cannot list the containers either
	err   error
}

func (e VersionError) Error() string {
	return "cannot run Podman, which every machine needs: " + e.err.Error()
}

func (e VersionError) Unwrap() error { return e.err }

// Version asks Podman for its version. It returns a VersionError if Podman fails.
func Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := run(ctx, "--version")
	if err != nil {
		return "", VersionError{CauseOf(ctx, err), err}
	}
	version, found := strings.CutPrefix(strings.TrimSpace(string(output)), "podman version ")
	if !found {
		return "", fmt.Errorf("podman --version answered %q, which has no version", output)
	}
	return version, nil
}
