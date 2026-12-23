// Package systemd asks things of the systemd of the current user.
package systemd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Control asks something of the systemd of the current user, as systemctl --user
// does, and returns what it answers.
func Control(ctx context.Context, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...) //nolint:gosec // G204: the packages that call this choose the arguments
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		// sudo does not say where the systemd of the user listens.
		command.Env = append(os.Environ(), fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d", os.Getuid()))
	}
	output, err := command.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return "", fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), bytes.TrimSpace(exit.Stderr))
	}
	if err != nil {
		return "", fmt.Errorf("services need systemd: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}
