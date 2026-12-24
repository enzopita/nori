package test

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// systemctlName is the program that nori asks to manage its services. The tests
// never reach the systemd of the computer that they run on: every computer of a
// test finds a stand-in first, which is this program under another name. The
// tests in test/machines use the real one.
const systemctlName = "systemctl"

// systemd is the stand-in for the systemd of one user. It keeps its state in
// the home directory of that user.
type systemd struct{ home string }

func (s systemd) state(name string) string { return filepath.Join(s.home, "systemd", name) }

// units is where a user puts the units that the systemd of that user reads.
func (s systemd) units() string { return filepath.Join(s.home, ".config", "systemd", "user") }

func (s systemd) wants() string { return filepath.Join(s.units(), "default.target.wants") }

// standInForSystemctl answers a command as systemctl does, and returns its exit
// code.
func standInForSystemctl(args []string) int {
	s := systemd{home: os.Getenv("HOME")}
	if err := s.run(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func (s systemd) run(args []string) error {
	if err := os.MkdirAll(s.state("loaded"), 0o700); err != nil {
		return err
	}
	if len(args) < 2 || args[0] != "--user" {
		return fmt.Errorf("the stand-in for systemctl is only for --user, and not for %v", args)
	}
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		return errors.New("Failed to connect to user scope bus via local transport: " +
			"$DBUS_SESSION_BUS_ADDRESS and $XDG_RUNTIME_DIR not defined")
	}
	if _, err := os.Stat(s.state("stopped")); err == nil {
		return errors.New("Failed to connect to user scope bus via local transport: No such file or directory")
	}
	unit := args[len(args)-1]
	if args[1] == "stop" && len(args) > 3 { // several apps
		for _, app := range args[2:] {
			if err := s.runForApp("stop", strings.TrimSuffix(app, ".service")); err != nil {
				return err
			}
		}
		return nil
	}
	if strings.HasPrefix(unit, appPrefix) {
		return s.runForApp(strings.Join(args[1:len(args)-1], " "), strings.TrimSuffix(unit, ".service"))
	}
	switch command := strings.Join(args[1:len(args)-1], " "); command {
	case "show --property=ActiveState --value":
		fmt.Println(s.activeState(unit))
		return nil
	case "show": // the limits that it can give, whose names are the last argument
		for name := range strings.SplitSeq(strings.TrimPrefix(unit, "--property="), ",") {
			limit, found := map[string]string{"DefaultLimitNOFILE": "524288", "DefaultLimitMEMLOCK": "8388608"}[name]
			if !found {
				limit = "infinity"
			}
			fmt.Println(name + "=" + limit)
		}
		return nil
	case "show --property=SystemState": // about no unit, and --value is the last one
		state := "running"
		if _, err := os.Stat(s.state("stopping")); err == nil {
			state = "stopping"
		}
		fmt.Println(state)
		return nil
	case "show --property=UserspaceTimestampMonotonic": // likewise
		fmt.Println(s.started())
		return nil
	case "stop":
		return s.stop(unit)
	case "enable --now":
		return errors.Join(s.enable(unit), s.start(unit))
	case "start":
		return s.start(unit)
	case "disable --now":
		return errors.Join(os.RemoveAll(filepath.Join(s.wants(), unit+".service")), s.stop(unit))
	case "reset-failed":
		if s.activeState(unit) != "failed" {
			return fmt.Errorf("Failed to reset failed state of unit %s.service: Unit %[1]s.service not loaded", unit)
		}
		return os.Remove(s.state(unit))
	case "":
		if unit == "daemon-reload" {
			if err := s.waitWhile("reloads-held"); err != nil {
				return err
			}
			if _, err := os.Stat(s.state("reloads-fail")); err == nil {
				return errors.New("Failed to reload daemon: Connection timed out")
			}
			return s.reload()
		}
	}
	return fmt.Errorf("the stand-in for systemctl does not know %v", args)
}

// started returns when systemd started, in microseconds of the monotonic clock.
func (s systemd) started() string {
	started, err := os.ReadFile(s.state("started"))
	if err != nil { // the machine did not restart in the test
		return "20126164"
	}
	return string(started)
}

// lock keeps the units that systemd knows as they are until the caller calls unlock.
// With unix.LOCK_EX, only the caller can read and change them. Each command runs in a
// process of its own, so the lock is on a file.
func (s systemd) lock(how int) (unlock func() error, err error) {
	file, err := os.OpenFile(s.state("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), how); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file.Close, nil
}

// loadedUnit returns a unit as systemd knows it.
func (s systemd) loadedUnit(unit string) (content []byte, err error) {
	unlock, err := s.lock(unix.LOCK_SH)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return os.ReadFile(filepath.Join(s.state("loaded"), unit+".service"))
}

// reload reads the units again. Until then, systemd uses the ones it knows.
func (s systemd) reload() (err error) {
	unlock, err := s.lock(unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := os.RemoveAll(s.state("loaded")); err != nil {
		return err
	}
	if err := os.MkdirAll(s.state("loaded"), 0o700); err != nil {
		return err
	}
	units, err := filepath.Glob(filepath.Join(s.units(), "*.service"))
	if err != nil {
		return err
	}
	for _, unit := range units {
		content, err := os.ReadFile(unit)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(s.state("loaded"), filepath.Base(unit)), content, 0o600); err != nil {
			return err
		}
	}
	return s.reloadApps()
}

func (s systemd) enable(unit string) error {
	if err := os.MkdirAll(s.wants(), 0o700); err != nil {
		return err
	}
	err := os.Symlink(filepath.Join(s.units(), unit+".service"), filepath.Join(s.wants(), unit+".service"))
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

// start runs what a unit says, and waits until it says that it is ready, if the
// unit promises that. What it prints goes to the journal.
func (s systemd) start(unit string) error {
	if s.process(unit) != nil {
		return nil
	}
	content, err := s.loadedUnit(unit)
	if err != nil {
		return fmt.Errorf("Failed to start %s.service: Unit %[1]s.service not found", unit)
	}
	settings := map[string]string{}
	for line := range strings.Lines(string(content)) {
		if name, value, found := strings.Cut(strings.TrimSpace(line), "="); found {
			settings[name] = value
		}
	}
	journal, err := os.OpenFile(s.state("journal"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer journal.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(journal.Fd()), &stat); err != nil {
		return err
	}
	notify := fmt.Sprintf("@nori-test-%d", os.Getpid())
	ready, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notify, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer ready.Close()

	// A shell reads these quotes as systemd does, except for the variables, which
	// systemd leaves as they are after a colon.
	line, keepsVariables := strings.CutPrefix(strings.ReplaceAll(settings["ExecStart"], "%%", "%"), ":")
	if keepsVariables {
		line = strings.ReplaceAll(line, "$", `\$`)
	}
	command := exec.Command("sh", "-c", "exec "+line)
	command.Stdout, command.Stderr = journal, journal
	command.Env = append(os.Environ(), fmt.Sprintf("JOURNAL_STREAM=%d:%d", stat.Dev, stat.Ino))
	if settings["Type"] == "notify" {
		command.Env = append(command.Env, "NOTIFY_SOCKET="+notify)
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	if err := os.WriteFile(s.state(unit), []byte(strconv.Itoa(command.Process.Pid)), 0o600); err != nil {
		return err
	}
	if settings["Type"] != "notify" {
		return nil
	}
	go func() {
		command.Wait() //nolint:errcheck // what it printed says why it ended
		ready.Close()
	}()
	message := make([]byte, 100)
	if err := ready.SetReadDeadline(time.Now().Add(patience)); err != nil {
		return err
	}
	n, err := ready.Read(message)
	if err != nil {
		return fmt.Errorf("Job for %s.service failed because the service did not say that it is ready: %w", unit, err)
	}
	if said := string(message[:n]); !slices.Contains(strings.Split(said, "\n"), "READY=1") {
		return fmt.Errorf("Job for %s.service failed because the service said %q, and not that it is ready", unit, said)
	}
	return nil
}

// activeState is "failed" for a unit whose process ended before anyone stopped
// it.
func (s systemd) activeState(unit string) string {
	if s.process(unit) != nil {
		return "active"
	}
	if _, err := os.Stat(s.state(unit)); err == nil {
		return "failed"
	}
	return "inactive"
}

// process returns the process of a unit, or nil if it does not run.
func (s systemd) process(unit string) *os.Process {
	content, err := os.ReadFile(s.state(unit))
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(string(content))
	if err != nil {
		return nil
	}
	process, err := os.FindProcess(pid)
	if err != nil || process.Signal(syscall.Signal(0)) != nil {
		return nil
	}
	return process
}

func (s systemd) stop(unit string) error {
	process := s.process(unit)
	if process == nil {
		return nil
	}
	if err := process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	for deadline := time.Now().Add(patience); s.process(unit) != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not stop", unit)
		}
	}
	return os.Remove(s.state(unit))
}

// systemd returns the stand-in for the systemd of the person on this computer.
func (c *computer) systemd() systemd { return systemd{home: c.home} }

// stopServices ends what a test left running.
func (c *computer) stopServices() {
	for _, unit := range []string{"nori-server", "nori-agent"} {
		if process := c.systemd().process(unit); process != nil {
			process.Kill() //nolint:errcheck // it fails only when the process has ended
		}
	}
}

// journal returns what the services of this computer printed.
func (c *computer) journal(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(c.systemd().state("journal"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// The real systemd does one thing at a time, and an agent creates several apps at the
// same time.
func TestStandInForSystemdReloadsWhileItIsAskedForMore(t *testing.T) {
	t.Parallel()
	s := systemd{home: t.TempDir()}
	const app = appPrefix + "abcdefghijkl"
	if err := os.MkdirAll(s.quadlets(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.quadlets(), app+".container"), []byte("[Service]\nRestart=always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.state("loaded"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.reload(); err != nil {
		t.Fatal(err)
	}
	const times = 200
	var asked sync.WaitGroup
	for name, ask := range map[string]func() error{
		"a reload":        s.reload,
		"another reload":  s.reload,
		"starting an app": func() error { return errors.Join(s.runForApp("stop", app), s.runForApp("start", app)) },
	} {
		asked.Go(func() {
			for range times {
				if err := ask(); err != nil {
					t.Errorf("%s fails: %v", name, err)
					return
				}
			}
		})
	}
	asked.Wait()
}

func TestStandInForSystemdAlwaysKnowsWhetherAnAppRuns(t *testing.T) {
	t.Parallel()
	s := systemd{home: t.TempDir()}
	const app = appPrefix + "abcdefghijkl"
	if err := os.MkdirAll(s.state(""), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.keepAppState(app, runningApp(0)); err != nil {
		t.Fatal(err)
	}
	var asked sync.WaitGroup
	asked.Go(func() {
		for range 1000 {
			if state := s.appState(app).Active; state != "active" {
				t.Errorf("while its state is written again, the app is %s, want active", state)
				return
			}
		}
	})
	asked.Go(func() {
		for range 1000 {
			if err := s.keepAppState(app, runningApp(0)); err != nil {
				t.Error(err)
				return
			}
		}
	})
	asked.Wait()
}
