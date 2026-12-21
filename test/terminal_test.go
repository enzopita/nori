package test

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// terminal is a command running in a terminal window.
type terminal struct {
	t       *testing.T
	cmd     *exec.Cmd
	control *os.File
	screen  output
	exited  chan struct{}
}

func (c *computer) openTerminal(args ...string) *terminal {
	c.t.Helper()
	control, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := unix.IoctlSetPointerInt(int(control.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		c.t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(control.Fd()), unix.TIOCGPTN)
	if err != nil {
		c.t.Fatal(err)
	}
	window, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		c.t.Fatal(err)
	}
	defer window.Close()

	term := &terminal{t: c.t, cmd: c.command(context.Background(), args...), control: control, exited: make(chan struct{})}
	term.cmd.Stdin, term.cmd.Stdout, term.cmd.Stderr = window, window, window
	term.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := term.cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	go func() {
		io.Copy(&term.screen, control) // fails when the command closes the terminal
		term.cmd.Wait()
		close(term.exited)
	}()
	c.t.Cleanup(func() { term.cmd.Process.Kill(); <-term.exited; control.Close() })
	return term
}

func (term *terminal) waitFor(text string) {
	term.t.Helper()
	for deadline := time.Now().Add(patience); !strings.Contains(term.screen.String(), text); {
		if time.Now().After(deadline) {
			term.t.Fatalf("the terminal does not show %q:\n%s", text, term.screen.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (term *terminal) typeKeys(keys string) {
	term.t.Helper()
	if _, err := term.control.WriteString(keys); err != nil {
		term.t.Fatal(err)
	}
}

func (term *terminal) exitCode() int {
	term.t.Helper()
	select {
	case <-term.exited:
	case <-time.After(patience):
		term.t.Fatalf("the command did not finish:\n%s", term.screen.String())
	}
	return term.cmd.ProcessState.ExitCode()
}

func TestLoginAsksForTheAccessTokenWithoutShowingIt(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	c := newComputer(t)
	term := c.openTerminal("login", s.address)
	term.waitFor("Access token: ")
	term.typeKeys(s.token() + "\r")
	if code := term.exitCode(); code != 0 {
		t.Errorf("login exited with %d", code)
	}
	if screen := term.screen.String(); strings.Contains(screen, s.token()) || !strings.Contains(screen, "Signed in") {
		t.Errorf("the terminal shows:\n%s", screen)
	}
}

func TestLoginCanBeInterrupted(t *testing.T) {
	t.Parallel()
	term := newComputer(t).openTerminal("login", "127.0.0.1")
	term.waitFor("Access token: ")
	term.typeKeys("\x03")
	if code := term.exitCode(); code == 0 {
		t.Error("an interrupted login exited with 0")
	}
}

func TestSessionIsReadableOnlyByItsOwnUser(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	c := newComputer(t)
	if r := c.nori(s.token(), "login", s.address); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}

	found := false
	err := filepath.WalkDir(c.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(content), s.token()) {
			return err
		}
		found = true
		info, err := entry.Info()
		if err == nil && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s holds the access token and has mode %v", path, info.Mode())
		}
		return err
	})
	if err != nil || !found {
		t.Errorf("found the session: %v, %v", found, err)
	}
}
