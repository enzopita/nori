package test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	return c.openTerminalFor(func(*exec.Cmd) {}, args...)
}

// openTerminalFor opens a terminal for a command that change prepares, which
// by then has the terminal as its input and its outputs.
func (c *computer) openTerminalFor(change func(*exec.Cmd), args ...string) *terminal {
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
	change(term.cmd)
	if err := term.cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	go func() {
		defer close(term.exited)
		io.Copy(&term.screen, control) //nolint:errcheck // it ends with an error when the command closes the terminal
		term.cmd.Wait()                //nolint:errcheck // how the command ended is for exitCode to tell
	}()
	c.t.Cleanup(func() { kill(term.cmd); <-term.exited; control.Close() })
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

// modes returns how the terminal treats what is typed.
func (term *terminal) modes() uint32 {
	term.t.Helper()
	settings, err := unix.IoctlGetTermios(int(term.control.Fd()), unix.TCGETS)
	if err != nil {
		term.t.Fatal(err)
	}
	return settings.Lflag
}

// showsWhatIsTyped reports whether the terminal shows the keys as they are
// typed, as it does until a command changes it.
func (term *terminal) showsWhatIsTyped() bool {
	term.t.Helper()
	return term.modes()&unix.ECHO != 0
}

// waitsForALine reports whether the terminal keeps the keys until the line
// ends, as it does until a command changes it.
func (term *terminal) waitsForALine() bool {
	term.t.Helper()
	return term.modes()&unix.ICANON != 0
}

// checkGivenBack checks that the terminal is as it was before the command
// asked for something that it must not show.
func (term *terminal) checkGivenBack() {
	term.t.Helper()
	if !term.showsWhatIsTyped() {
		term.t.Error("the terminal still hides what is typed")
	}
	if !term.waitsForALine() {
		term.t.Error("the terminal still gives each key to the command as it is typed")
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
	if term.showsWhatIsTyped() {
		t.Error("the terminal shows what is typed while it asks for the access token")
	}
	term.typeKeys(s.token() + "\r")
	if code := term.exitCode(); code != 0 {
		t.Errorf("login exited with %d", code)
	}
	screen := term.screen.String()
	if strings.Contains(screen, s.token()) {
		t.Errorf("the terminal shows the access token:\n%s", screen)
	}
	if !strings.Contains(screen, "Signed in") {
		t.Errorf("the terminal does not say that the person signed in:\n%s", screen)
	}
}

func TestLoginRefusesWhatIsNotAnAddressBeforeItAsksForTheAccessToken(t *testing.T) {
	t.Parallel()
	term := newComputer(t).openTerminal("login", "my server")
	if code := term.exitCode(); code != exitFailure {
		t.Errorf("login exited with %d, want %d", code, exitFailure)
	}
	screen := term.screen.String()
	if strings.Contains(screen, "Access token: ") {
		t.Errorf("login asked for the access token:\n%s", screen)
	}
	if !strings.Contains(screen, "not the address of a server") {
		t.Errorf("the terminal does not blame the address:\n%s", screen)
	}
}

func TestLoginTakesAnAccessTokenThatIsPasted(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	term := newComputer(t).openTerminal("login", s.address)
	term.waitFor("Access token: ")
	// A terminal marks what is pasted, when the program before asked it to.
	term.typeKeys("\x1b[200~" + s.token() + "\r\x1b[201~")
	if code := term.exitCode(); code != 0 {
		t.Errorf("login exited with %d:\n%s", code, term.screen.String())
	}
}

func TestLoginThatEndsEarlyGivesTheTerminalBack(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*terminal){
		"interrupted with Ctrl+C":    func(term *terminal) { term.typeKeys("\x03") },
		"given nothing, with Ctrl+D": func(term *terminal) { term.typeKeys("\x04") },
		"stopped from outside": func(term *terminal) {
			if err := term.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				term.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			term := newComputer(t).openTerminal("login", "127.0.0.1")
			term.waitFor("Access token: ")
			end(term)
			if code := term.exitCode(); code == 0 {
				t.Error("login exited with 0")
			}
			term.checkGivenBack()
		})
	}
}

func TestLoginThatCannotAskGivesTheTerminalBack(t *testing.T) {
	t.Parallel()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read.Close() // nobody reads what the command says
	defer write.Close()

	term := newComputer(t).openTerminalFor(func(cmd *exec.Cmd) { cmd.Stderr = write }, "login", "127.0.0.1")
	if code := term.exitCode(); code == 0 {
		t.Error("login exited with 0")
	}
	term.checkGivenBack()
}
