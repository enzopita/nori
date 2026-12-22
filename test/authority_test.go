package test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// authority writes the certificate authority of the server that the person at
// the computer signed in to where other tools find it, and returns its path.
func (c *computer) authority() string {
	c.t.Helper()
	r := c.nori("", "ca")
	if r.exitCode != 0 {
		c.t.Fatalf("ca exited with %d: %s", r.exitCode, r.stderr)
	}
	path := filepath.Join(c.home, "nori-ca.pem")
	if err := os.WriteFile(path, []byte(r.stdout), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return path
}

// curl asks a server who is behind an access token, as the README says to do it
// with another tool.
func (c *computer) curl(authority, token, address string, args ...string) result {
	c.t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		if os.Getenv("CI") != "" {
			c.t.Fatal(err)
		}
		c.t.Skip(err)
	}
	header := filepath.Join(c.home, "header.txt")
	if err := os.WriteFile(header, []byte("Authorization: Bearer "+token+"\n"), 0o600); err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), patience)
	defer cancel()
	command := append([]string{
		"curl", "--silent", "--show-error", "--cacert", authority, "--header", "@" + header, "https://" + address + "/api/v1/whoami",
	}, args...)
	if c.network != nil {
		command = c.network.inside(command...)
	}
	return runToEnd(ctx, c.t, exec.CommandContext(ctx, command[0], command[1:]...))
}

// curlRefuses is the exit code of curl when it does not trust a server.
const curlRefuses = 60

func (r result) checkShowsAdmin(t *testing.T) {
	t.Helper()
	if r.exitCode != 0 {
		t.Errorf("curl exited with %d: %s", r.exitCode, r.stderr)
	}
	if !strings.Contains(r.stdout, `"user":"admin"`) {
		t.Errorf("curl printed %q, want it to show who has the access token", r.stdout)
	}
}

func TestToolVerifiesTheServerOnItsOwnComputer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	c.curl(c.authority(), s.token(), s.address).checkShowsAdmin(t)
}

func TestToolRefusesAnotherServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	other := newComputer(t).startServer()

	r := c.curl(c.authority(), s.token(), other.address)
	if r.exitCode != curlRefuses {
		t.Errorf("curl exited with %d, want %d: %s", r.exitCode, curlRefuses, r.stderr)
	}
}

func TestToolSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	i := startImpostor(t, "127.0.0.1:0", forgedCertificate(t, publicCertificates(t, s.address)...))

	r := c.curl(c.authority(), s.token(), i.listener.Addr().String())
	if r.exitCode != curlRefuses {
		t.Errorf("curl exited with %d, want %d: %s", r.exitCode, curlRefuses, r.stderr)
	}
	i.checkReceivedNothing(t)
}

func TestCertificateAuthorityOfAnImpostorIsNotPrinted(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	certificate := forgedCertificate(t, publicCertificates(t, s.address)...)
	s.stop()
	startImpostor(t, s.address, certificate)

	r := c.nori("", "ca")
	if r.exitCode != exitUntrusted {
		t.Errorf("ca exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
	}
	if r.stdout != "" {
		t.Errorf("ca printed %q", r.stdout)
	}
}

func TestCertificateAuthorityNeedsASession(t *testing.T) {
	t.Parallel()
	if r := newComputer(t).nori("", "ca"); r.exitCode != exitUnauthenticated {
		t.Errorf("ca exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
	}
}

func TestCertificateAuthorityInJSONHasTheFingerprintOfTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--json")
	started := parseJSON(t, s.stdout.String())
	c.signInAt(started["address"], started["access_token"])

	r := c.nori("", "ca", "--json")
	if r.exitCode != 0 {
		t.Fatalf("ca exited with %d: %s", r.exitCode, r.stderr)
	}
	answer := parseJSON(t, r.stdout)
	want := started["fingerprint"]
	if answer["fingerprint"] != want {
		t.Errorf("the fingerprint is %q, want %q", answer["fingerprint"], want)
	}
	block, rest := pem.Decode([]byte(answer["certificate"]))
	if block == nil {
		t.Fatalf("%q is not a certificate in PEM", answer["certificate"])
	}
	if len(rest) != 0 {
		t.Errorf("the certificate is followed by %q", rest)
	}
	if sum := sha256.Sum256(block.Bytes); hex.EncodeToString(sum[:]) != want {
		t.Errorf("the fingerprint of the certificate is %x, want %s", sum, want)
	}
}

func TestServerOffersNoCertificateAuthorityWhenItCannotBeReached(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	s.stop()

	r := c.nori("", "ca")
	if r.exitCode != exitFailure {
		t.Errorf("ca exited with %d, want %d", r.exitCode, exitFailure)
	}
	if want := "cannot use the server at " + s.address; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to mention %q", r.stderr, want)
	}
}
