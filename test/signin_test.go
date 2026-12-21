package test

import (
	"crypto/x509"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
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
	if r := laptop.nori(s.token()+"\n", "login", s.address); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}

	r := laptop.nori("", "whoami")
	if want := "User:       admin\nPermission: admin\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("whoami exited with %d and printed %q, want %q\n%s", r.exitCode, r.stdout, want, r.stderr)
	}
}

func TestSignInSurvivesARestartOfTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	if r := c.nori(s.token(), "login", s.address); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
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
	stolen := publicCertificates(t, s.address)

	for name, certificates := range map[string][]*x509.Certificate{
		"with its own certificate":                         nil,
		"that also presents the certificates of my server": stolen,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startImpostor(t, "127.0.0.1:0", certificates...)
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
	if r := c.nori(s.token(), "login", s.address); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
	stolen := publicCertificates(t, s.address)
	s.stop()

	i := startImpostor(t, s.address, stolen...)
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
	if r := c.nori(s.token(), "login", s.address); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}

	c.nori("hunter2", "login", s.address)

	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
}
