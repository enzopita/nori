package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFirstStartPrintsAnAccessTokenOnce(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := filepath.Join(t.TempDir(), "data")

	first := c.startServer("--data", data)
	if found := tokenPattern.FindAllString(first.stdout.String(), -1); len(found) != 1 {
		t.Errorf("first start printed %d access tokens, want 1:\n%s", len(found), first.stdout.String())
	}
	first.stop()

	second := c.startServer("--data", data)
	second.stop()
	if printed := second.stdout.String() + second.stderr.String(); tokenPattern.MatchString(printed) {
		t.Errorf("second start printed an access token:\n%s", printed)
	}
}

// modes returns the mode of everything in a directory, and of the directory
// itself, by path. If a program that runs gives a file another name meanwhile, it looks
// at all of them again, because it can have passed that name already.
func modes(t *testing.T, dir string) map[string]fs.FileMode {
	t.Helper()
	var found map[string]fs.FileMode
	waitUntil(t, "no file of "+dir+" goes away while the test looks at the modes", func() bool {
		found = map[string]fs.FileMode{}
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			found[path] = info.Mode()
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	})
	return found
}

func TestDataIsReadableOnlyByItsOwnUser(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web")

	for name, dir := range map[string]string{
		"of the server": filepath.Join(admin.home, ".local", "share", "nori"),
		"of the agent":  filepath.Join(m.home, ".local", "share", "nori-agent"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found := modes(t, dir)
			if len(found) < 2 {
				t.Errorf("%s has no data", dir)
			}
			for path, mode := range found {
				if mode.Perm()&0o077 != 0 {
					t.Errorf("%s has mode %v, so other users can reach it", path, mode)
				}
			}
		})
	}
}

func TestSignInFromAnotherComputer(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	laptop := newComputer(t)
	laptop.signIn(s)

	r := laptop.nori("", "whoami")
	if r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "User:       admin\nPermission: admin\nCovers:     the whole installation\n"; r.stdout != want {
		t.Errorf("whoami printed %q, want %q", r.stdout, want)
	}
}

func TestSignInSurvivesARestartOfTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	s.stop()
	c.startServer("--listen", s.address)

	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
}

// Exit codes a tool can rely on.
const (
	exitFailure         = 1 // anything else that went wrong
	exitUnauthenticated = 3 // the access token, or the join token, is missing or refused
	exitUntrusted       = 4 // the server is not the expected one
	exitDenied          = 5 // the permission is not enough
	exitNotDone         = 7 // the change did not work
	exitConflict        = 8 // something else has it, has to end first, or has to be seen first
	exitOffline         = 9 // the machine is offline, and nothing changed
	exitNotKnown        = 10
)

func TestLoginRefusesAnotherServer(t *testing.T) {
	t.Parallel()
	mine := newComputer(t).startServer()
	other := newComputer(t).startServer()

	c := newComputer(t)
	r := c.nori(mine.token(), "login", other.address)
	if r.exitCode != exitUntrusted {
		t.Errorf("login exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
	}
	if !strings.Contains(r.stderr, "not the server") {
		t.Errorf("login did not explain the refusal: %s", r.stderr)
	}
}

func TestLoginRefusesWhatIsNotAnAddress(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	for name, address := range map[string]string{
		"nothing":                 "",
		"a port and no host":      ":6674",
		"a host and a colon":      "127.0.0.1:",
		"a port out of range":     "127.0.0.1:99999",
		"a space":                 "my server",
		"a mistyped IPv4 address": "10.0.0.300:6674",
		"a host name with nothing between two dots": "my..server:6674",
		"an IPv4 address in brackets":               "[127.0.0.1]:6674",
		"a host name in brackets":                   "[localhost]:6674",
		"an IPv6 address with a zone":               "[fe80::1%eth0]:6674",
		"an IPv6 address with a path in it":         "[::1%/api/openapi.json?]:6674",
		"a user":                                    "admin@" + s.address,
		"a path":                                    s.address + "/api/openapi.json",
		"a query":                                   s.address + "?",
		"a fragment":                                s.address + "#",
		"another scheme":                            "http://" + s.address,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			r := c.nori(s.token(), "login", address)
			if r.exitCode != 1 {
				t.Errorf("login exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, "not the address of a server") {
				t.Errorf("printed %q, want it to blame the address", r.stderr)
			}
			if r := c.nori("", "whoami"); r.exitCode != exitUnauthenticated {
				t.Errorf("whoami afterwards exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
			}
		})
	}
}

func TestLoginAcceptsAnAddressInOtherForms(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	_, port, err := net.SplitHostPort(s.address)
	if err != nil {
		t.Fatal(err)
	}

	for name, address := range map[string]string{
		"a URL":                            "https://" + s.address + "/",
		"a host name":                      "localhost:" + port,
		"a host name that ends with a dot": "localhost.:" + port,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			if r := c.nori(s.token(), "login", address); r.exitCode != 0 {
				t.Errorf("login exited with %d: %s", r.exitCode, r.stderr)
			}
			if r := c.nori("", "whoami"); r.exitCode != 0 {
				t.Errorf("whoami afterwards exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

func TestLoginSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	public := publicCertificates(t, s.address)

	for name, certificate := range map[string]tls.Certificate{
		"with its own certificate":                         forgedCertificate(t, newMLDSAKey(t)),
		"that also presents the certificates of my server": forgedCertificate(t, newMLDSAKey(t), public...),
		"that presents only the certificates of my server": {Certificate: public, PrivateKey: newMLDSAKey(t)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startImpostor(t, "127.0.0.1:0", certificate)
			r := newComputer(t).nori(s.token(), "login", i.listener.Addr().String())
			if r.exitCode != exitUntrusted {
				t.Errorf("login exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
			}
			i.checkReceivedNothing(t)
		})
	}
}

func TestServerThatHangsUpIsNotTakenForAnImpostor(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"before it answers":           "",
		"in the middle of its answer": "\x16\x03\x03", // the start of a TLS record
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close() })
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				// Both fail when the client left, and then the check below says so.
				conn.Read(make([]byte, 4096)) //nolint:errcheck // until the client has said hello
				conn.Write([]byte(answer))    //nolint:errcheck // see above
			}()

			token := "nori_" + strings.Repeat("0", 64) + "_A"
			r := newComputer(t).nori(token, "login", listener.Addr().String())
			if r.exitCode != 1 {
				t.Errorf("login exited with %d, want 1: %s", r.exitCode, r.stderr)
			}
			if !strings.Contains(r.stderr, "cannot use the server") {
				t.Errorf("printed %q, want it to say that the server cannot be used", r.stderr)
			}
		})
	}
}

func TestSignedInCommandSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	certificate := forgedCertificate(t, newMLDSAKey(t), publicCertificates(t, s.address)...)
	s.stop()

	i := startImpostor(t, s.address, certificate)
	if r := c.nori("", "whoami"); r.exitCode != exitUntrusted {
		t.Errorf("whoami exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
	}
	i.checkReceivedNothing(t)
}

func TestMissingOrWrongAccessTokenIsRefused(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	token := s.token()
	unknown := otherToken(token)

	for name, test := range map[string]struct {
		stdin   string
		args    []string
		message string
	}{
		"before signing in":             {"", []string{"whoami"}, "nori login"},
		"login without an access token": {"\n", []string{"login", s.address}, "no access token"},
		"login with something else":     {"hunter2", []string{"login", s.address}, "not a Nori token"},
		"login with two lines":          {token + "\nsecond", []string{"login", s.address}, "not a Nori token"},
		"login with an unknown token":   {unknown, []string{"login", s.address}, "refused the access token"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			r := c.nori(test.stdin, test.args...)
			if r.exitCode != exitUnauthenticated {
				t.Errorf("exited with %d, want %d", r.exitCode, exitUnauthenticated)
			}
			if !strings.Contains(r.stderr, test.message) {
				t.Errorf("printed %q, want it to mention %q", r.stderr, test.message)
			}
			if r := c.nori("", "whoami"); r.exitCode != exitUnauthenticated {
				t.Errorf("whoami afterwards exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
			}
		})
	}
}

func TestRefusedAccessTokenIsNotBlamedOnTheConnection(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	r := newComputer(t).nori(otherToken(s.token()), "login", s.address)
	if strings.Contains(r.stderr, "cannot use the server") {
		t.Errorf("printed %q, although the server answered", r.stderr)
	}
}

func TestServerThatCannotBeReachedIsBlamed(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	s.stop()

	r := c.nori("", "whoami")
	if r.exitCode != 1 {
		t.Errorf("whoami exited with %d, want 1", r.exitCode)
	}
	if want := "cannot use the server at " + s.address; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to mention %q", r.stderr, want)
	}
}

func TestFailedLoginKeepsTheCurrentSession(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)

	c.nori("hunter2", "login", s.address)

	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAccessTokenIsNotReadableInTheServerData(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	c := newComputer(t)
	s := c.startServer("--data", data)
	c.signIn(s)
	secret := s.token()[strings.LastIndex(s.token(), "_")+1:]

	check := func() {
		t.Helper()
		files, err := os.ReadDir(data)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatal("the server keeps no data to look at")
		}
		for _, file := range files {
			content, err := os.ReadFile(filepath.Join(data, file.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(content, []byte(secret)) {
				t.Errorf("%s contains the access token", file.Name())
			}
		}
	}
	check()
	s.stop()
	check()
}

func TestFailedFirstStartDoesNotLoseTheAccessToken(t *testing.T) {
	t.Parallel()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { full.Close() })

	for name, test := range map[string]struct {
		address string
		output  io.Writer
	}{
		"address in use":           {busy.Addr().String(), io.Discard},
		"output cannot be written": {"127.0.0.1:0", full},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			failing := c.command(ctx, "server", "--listen", test.address)
			failing.Stdout = test.output
			err := failing.Run()
			if ctx.Err() != nil {
				t.Fatalf("the server kept running: %v", err)
			}
			if err == nil {
				t.Fatal("the server did not fail")
			}
			c.startServer().token()
		})
	}
}

func TestSessionIsReadableOnlyByItsOwnUser(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	c := newComputer(t)
	c.signIn(s)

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
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Error("no file holds the access token, so the session was not found")
	}
}

// endless is input that never ends. It comes a little at a time, so that a
// login that reads all of it runs out of patience before the computer runs out
// of memory.
type endless struct{}

func (endless) Read(p []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return copy(p, strings.Repeat("A", 512)), nil
}

func TestLoginGivesUpOnInputThatNeverEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	login := newComputer(t).command(ctx, "login", "127.0.0.1")
	login.Stdin = endless{}
	err := login.Run()
	if ctx.Err() != nil {
		t.Fatal("login kept reading")
	}
	if exit := new(exec.ExitError); !errors.As(err, &exit) {
		t.Fatalf("login did not run until it failed: %v", err)
	}
	if code := login.ProcessState.ExitCode(); code != exitUnauthenticated {
		t.Errorf("login exited with %d, want %d", code, exitUnauthenticated)
	}
}

func TestLoginCanBeStoppedWhileItWaitsForAScript(t *testing.T) {
	t.Parallel()
	login := newComputer(t).command(t.Context(), "login", "127.0.0.1")
	script, err := login.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer script.Close()
	if err := login.Start(); err != nil {
		t.Fatal(err)
	}
	waitForPipe(t, login.Process.Pid, "read") // by then, it handles signals
	if err := login.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	giveUp := time.AfterFunc(patience, func() { kill(login) })
	defer giveUp.Stop()
	err = login.Wait()
	if !login.ProcessState.Exited() {
		t.Fatalf("login did not stop by itself: %v", login.ProcessState)
	}
	if err == nil {
		t.Error("login exited with 0, although it never got an access token")
	}
}

func TestServerStoppedWhileShowingTheFirstAccessTokenKeepsIt(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := t.TempDir()

	// Output that nobody reads yet: the server waits there to show the token.
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	size, err := unix.FcntlInt(write.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := write.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	var stderr bytes.Buffer
	first := c.command(ctx, "server", "--listen", "127.0.0.1:0", "--data", data)
	first.Stdout, first.Stderr = write, &stderr
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	write.Close()
	waitForPipe(t, first.Process.Pid, "write")
	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// No output tells when the server has handled the signal. Waiting lets it
	// handle the signal while it still waits on the pipe, which is when the bug
	// shows; a fixed server passes with or without the wait.
	time.Sleep(200 * time.Millisecond)
	shown, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		t.Errorf("the server stopped with %v\n%s", err, stderr.String())
	}

	s := c.startServer("--data", data)
	if r := c.nori(tokenPattern.FindString(string(shown)), "login", s.address); r.exitCode != 0 {
		t.Errorf("login with the token it showed exited with %d: %s", r.exitCode, r.stderr)
	}
}

// waitForPipe waits until a thread of a process waits to read from a pipe, or
// to write to one.
func waitForPipe(t *testing.T, pid int, operation string) {
	t.Helper()
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/wchan", pid))
		if err != nil {
			t.Fatal(err)
		}
		for _, thread := range threads {
			if waiting, err := os.ReadFile(thread); err == nil && strings.Contains(string(waiting), "pipe_"+operation) {
				return
			}
		}
	}
	t.Fatalf("the process never waited to %s a pipe", operation)
}
