package agent

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/api"
)

// describe returns what the server shows of this machine.
func describe(ctx context.Context) (api.MachineDescription, error) {
	version, err := PodmanVersion(ctx)
	if err != nil {
		return api.MachineDescription{}, err
	}
	description := api.MachineDescription{Architecture: runtime.GOARCH, PodmanVersion: api.PodmanVersion(version)}
	if err := description.Check(); err != nil {
		return api.MachineDescription{}, err
	}
	return description, nil
}

// PodmanVersion asks Podman for its version.
func PodmanVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "podman", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("cannot run Podman, which every machine needs: %w", err)
	}
	version, found := strings.CutPrefix(strings.TrimSpace(string(output)), "podman version ")
	if !found {
		return "", fmt.Errorf("podman --version answered %q, which has no version", output)
	}
	return version, nil
}
