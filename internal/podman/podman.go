// Package podman is the only one that knows Podman, Quadlet and how systemd runs
// containers. The rest of the agent speaks of machines and containers.
package podman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/enzopita/nori/internal/api"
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

// Containers returns every container that Podman shows to the user who runs the
// agent, including the stopped ones.
func Containers(ctx context.Context) ([]api.ContainerDescription, error) {
	output, err := run(ctx, "ps", "--all", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("cannot list the containers: %w", err)
	}
	var listed []struct {
		Names   []string `json:"Names"`
		Image   string   `json:"Image"`
		State   string   `json:"State"`
		Created int64    `json:"Created"` // seconds since 1970
	}
	if err := json.Unmarshal(output, &listed); err != nil {
		return nil, fmt.Errorf("cannot read the containers that Podman listed: %w", err)
	}
	found := make([]api.ContainerDescription, 0, len(listed))
	for _, container := range listed {
		if len(container.Names) == 0 {
			return nil, errors.New("one of the containers that Podman listed has no name")
		}
		found = append(found, api.ContainerDescription{
			Name:      container.Names[0], // Podman gives each container one name
			Image:     container.Image,
			State:     container.State,
			CreatedAt: time.Unix(container.Created, 0).UTC(),
		})
	}
	return found, nil
}

// run runs a command of Podman and returns what it printed. If ctx ends
// first, it stops the command. Podman without root runs in a second process,
// which ends only if the first one can pass the signal on, and which would
// otherwise keep the output open.
func run(ctx context.Context, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "podman", args...) //nolint:gosec // G204: only this file chooses the arguments
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = time.Second
	output, err := command.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && len(exit.Stderr) > 0 {
		return nil, fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
	}
	if err != nil {
		return nil, err
	}
	return output, nil
}

// Version asks Podman for its version.
func Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := run(ctx, "--version")
	if err != nil {
		return "", fmt.Errorf("cannot run Podman, which every machine needs: %w", err)
	}
	version, found := strings.CutPrefix(strings.TrimSpace(string(output)), "podman version ")
	if !found {
		return "", fmt.Errorf("podman --version answered %q, which has no version", output)
	}
	return version, nil
}
