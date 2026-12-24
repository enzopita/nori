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

// RuntimeFolder is where the systemd of the current user listens, and where what the
// user runs keeps files until the machine turns off.
func RuntimeFolder() string {
	if folder := os.Getenv("XDG_RUNTIME_DIR"); folder != "" {
		return folder
	}
	return fmt.Sprintf("/run/user/%d", os.Getuid()) // sudo does not say it
}

// Control asks something of the systemd of the current user, as systemctl --user
// does, and returns what it answers.
//
// A question, such as show, needs no time limit. If systemd does not answer, systemctl gives
// up by itself, as measured: after 25 seconds with version 262 or, if it hears nothing since
// the connection began, after 45, and after 90 with versions 257 and 259. A shorter limit
// could leave an app stopped because systemd was busy for a moment.
func Control(ctx context.Context, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...) //nolint:gosec // G204: the packages that call this choose the arguments
	command.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+RuntimeFolder())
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
