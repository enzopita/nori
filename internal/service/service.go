// Package service keeps Nori running as services of the current user. No other
// package knows about systemd.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/private"
)

// Service is a nori command that systemd starts with the machine, and starts
// again if it ends.
type Service struct {
	Name        string // what systemd calls it
	Description string
	SaysReady   bool // whether the command calls SayReady
	GivesUpWith int  // exit code after which starting it again is useless
}

var errRoot = errors.New("nori never runs as root. Do this as the user that will run it: sudo -iu nori")

// Install makes the service run nori with these arguments from now on. If the
// service runs already, it is stopped while prepare runs, and if prepare fails
// it goes on as it was.
func (s Service) Install(ctx context.Context, arguments []string, prepare func() error) error {
	if os.Getuid() == 0 {
		return errRoot
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	state, err := s.state(ctx)
	if err != nil {
		return err
	}
	running := state != stateInactive && state != stateFailed
	if running {
		if _, err := systemctl(ctx, "stop", s.Name); err != nil {
			return err
		}
	}
	// From here on, interrupting nori does not leave the service stopped.
	unstoppable := context.WithoutCancel(ctx)
	if err := prepare(); err != nil {
		if running {
			_, startErr := systemctl(unstoppable, "start", s.Name)
			return errors.Join(err, startErr)
		}
		return err
	}
	if err := s.write(append([]string{program}, arguments...)); err != nil {
		return err
	}
	if _, err := systemctl(unstoppable, "daemon-reload"); err != nil {
		return err
	}
	if _, err := systemctl(unstoppable, "enable", "--now", s.Name); err != nil {
		return fmt.Errorf("%w\nIts log can say why: %s", err, s.LogCommand())
	}
	return nil
}

// What systemd says of a service that does not run, and will not on its own.
const (
	stateInactive = "inactive"
	stateFailed   = "failed"
)

// state asks systemd whether the service runs. The answer is stateInactive if
// systemd does not know the service.
func (s Service) state(ctx context.Context) (string, error) {
	state, err := systemctl(ctx, "show", "--property=ActiveState", "--value", s.Name)
	if err != nil {
		return "", fmt.Errorf("%w\nTo find what is missing on this machine: nori doctor", err)
	}
	return state, nil
}

// ErrNotInstalled means that a service was not installed for the current user.
var ErrNotInstalled = errors.New("not installed as a service")

// Uninstall stops the service, and systemd forgets it.
func (s Service) Uninstall(ctx context.Context) error {
	path, err := s.path()
	if err != nil {
		return err
	}
	state, err := s.state(ctx)
	if err != nil {
		return err
	}
	if state == stateFailed {
		// Otherwise, systemd keeps listing it.
		if _, err := systemctl(ctx, "reset-failed", s.Name); err != nil {
			return err
		}
	}
	if _, err := systemctl(ctx, "disable", "--now", s.Name); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_, err = systemctl(ctx, "daemon-reload")
	return err
}

// Arguments returns the ones that the service runs nori with, or
// ErrNotInstalled.
func (s Service) Arguments() ([]string, error) {
	path, err := s.path()
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s is %w", s.Name, ErrNotInstalled)
	}
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(content)) {
		if command, found := strings.CutPrefix(line, commandSetting); found {
			arguments, err := unquote(command)
			if err != nil {
				return nil, fmt.Errorf("read the command in %s: %w", path, err)
			}
			return arguments[1:], nil
		}
	}
	return nil, fmt.Errorf("%s has no command", path)
}

// LogCommand is the command that shows the log of the service.
func (s Service) LogCommand() string { return "journalctl --user --unit " + s.Name }

// path is where the systemd of the current user looks for the service.
func (s Service) path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", s.Name+".service"), nil
}

// commandSetting starts the line with the command of the service. The colon
// keeps systemd from replacing variables in it.
const commandSetting = "ExecStart=:"

// write writes the file that describes the service to systemd.
func (s Service) write(command []string) error {
	path, err := s.path()
	if err != nil {
		return err
	}
	started := "exec"
	if s.SaysReady {
		started = "notify"
	}
	// The network that the service needs can appear long after the machine
	// started, so systemd never stops trying.
	unit := fmt.Sprintf(`# Written by nori, which replaces it. Add changes of your own with:
# systemctl --user edit %s

[Unit]
Description=%s
StartLimitIntervalSec=0

[Service]
Type=%s
%s%s
Restart=always
RestartSec=2
RestartPreventExitStatus=%d

[Install]
WantedBy=default.target
`, s.Name, s.Description, started, commandSetting, quote(command), s.GivesUpWith)
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	return file.Replace([]byte(unit))
}

// quote writes a command so that systemd reads it back as it is. Systemd knows
// the same escapes as Go, and replaces what follows a percent sign.
func quote(command []string) string {
	quoted := make([]string, len(command))
	for i, argument := range command {
		quoted[i] = strings.ReplaceAll(strconv.Quote(argument), "%", "%%")
	}
	return strings.Join(quoted, " ")
}

// unquote reads what quote writes.
func unquote(line string) ([]string, error) {
	var command []string
	for rest := strings.TrimSpace(line); rest != ""; rest = strings.TrimSpace(rest) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return nil, err
		}
		argument, err := strconv.Unquote(quoted)
		if err != nil {
			return nil, err
		}
		command = append(command, strings.ReplaceAll(argument, "%%", "%"))
		rest = rest[len(quoted):]
	}
	if len(command) == 0 {
		return nil, errors.New("it is empty")
	}
	return command, nil
}

// systemctl asks something of the systemd of the current user, and returns what
// it answers.
func systemctl(ctx context.Context, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...) //nolint:gosec // G204: only this package chooses the arguments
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
