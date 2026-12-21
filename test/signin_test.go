package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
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

func TestServerDataIsReadableOnlyByItsOwnUser(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	c.startServer()

	files := 0
	err := filepath.WalkDir(filepath.Join(c.home, ".local", "share", "nori"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files++
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, so other users can reach it", path, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Error("the server created no data")
	}
}

func TestSignInFromAnotherComputer(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	laptop := newComputer(t)
	laptop.signIn(s)

	r := laptop.nori("", "whoami")
	if want := "User:       admin\nPermission: admin\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("whoami exited with %d and printed %q, want %q\n%s", r.exitCode, r.stdout, want, r.stderr)
	}
}

func TestSignInSurvivesARestartOfTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	s.stop()
	c.startServer("--listen", s.address)

	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
}

// Exit codes a tool can rely on.
const (
	exitUnauthenticated = 3 // the access token is missing or refused
	exitUntrusted       = 4 // the server is not the expected one
	exitDenied          = 5 // the permission is not enough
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

func TestLoginSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	public := publicCertificates(t, s.address)

	for name, certificate := range map[string]tls.Certificate{
		"with its own certificate":                         forgedCertificate(t),
		"that also presents the certificates of my server": forgedCertificate(t, public...),
		"that presents only the certificates of my server": {Certificate: public, PrivateKey: forgedCertificate(t).PrivateKey},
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

func TestSignedInCommandSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	certificate := forgedCertificate(t, publicCertificates(t, s.address)...)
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
	unknown := token[:len(token)-4] + "AAAA"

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
		if err != nil || len(files) == 0 {
			t.Fatalf("read the data: %d files, %v", len(files), err)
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
	defer busy.Close()
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()

	for name, test := range map[string]struct {
		address string
		output  io.Writer
	}{
		"address in use":           {busy.Addr().String(), io.Discard},
		"output cannot be written": {"127.0.0.1:0", full},
	} {
		t.Run(name, func(t *testing.T) {
			c := newComputer(t)
			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			failing := c.command(ctx, "server", "--listen", test.address)
			failing.Stdout = test.output
			if err := failing.Run(); err == nil || ctx.Err() != nil {
				t.Fatalf("the server did not fail: %v", err)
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
	if err != nil || !found {
		t.Errorf("found the session: %v, %v", found, err)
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
	time.Sleep(200 * time.Millisecond) // until it handles signals and waits
	login.Process.Signal(syscall.SIGTERM)

	kill := time.AfterFunc(patience, func() { login.Process.Kill() })
	defer kill.Stop()
	login.Wait()
	if !login.ProcessState.Exited() {
		t.Errorf("login did not stop: %v", login.ProcessState)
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
	waitForPipeWrite(t, first.Process.Pid)
	first.Process.Signal(syscall.SIGTERM)
	// No output tells when the server has handled the signal. Waiting lets it
	// handle the signal while it still waits on the pipe, which is when the bug
	// shows; a fixed server passes with or without the wait.
	time.Sleep(200 * time.Millisecond)
	shown, _ := io.ReadAll(read)
	if err := first.Wait(); err != nil {
		t.Errorf("the server stopped with %v\n%s", err, stderr.String())
	}

	s := c.startServer("--data", data)
	if r := c.nori(tokenPattern.FindString(string(shown)), "login", s.address); r.exitCode != 0 {
		t.Errorf("login with the token it showed exited with %d: %s", r.exitCode, r.stderr)
	}
}

// waitForPipeWrite waits until a thread of a process waits to write to a pipe.
func waitForPipeWrite(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/wchan", pid))
		if err != nil {
			t.Fatal(err)
		}
		for _, thread := range threads {
			if waiting, err := os.ReadFile(thread); err == nil && strings.Contains(string(waiting), "pipe_write") {
				return
			}
		}
	}
	t.Fatal("the process never waited to write to a pipe")
}
