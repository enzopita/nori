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

// Version returns the number of the version of systemd, such as 257.
func Version(ctx context.Context) (int, error) {
	output, err := exec.CommandContext(ctx, "systemctl", "--version").Output()
	if err != nil {
		return 0, fmt.Errorf("cannot run systemctl: %w", err)
	}
	line, _, _ := strings.Cut(string(output), "\n")
	var number int
	if _, err := fmt.Sscanf(line, "systemd %d", &number); err != nil {
		return 0, fmt.Errorf("systemctl says that the version of systemd is %q, which is not a version", line)
	}
	return number, nil
}
