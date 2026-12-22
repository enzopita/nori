package test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	run := exec.CommandContext(ctx, command[0], command[1:]...)
	if c.openSSL != "" {
		run.Env = append(os.Environ(), "OPENSSL_CONF="+c.openSSL)
	}
	return runToEnd(ctx, c.t, run)
}

// withoutMLDSA is the same computer with an OpenSSL that knows only ECDSA. The
// versions before 3.5 do not know ML-DSA.
func (c *computer) withoutMLDSA() *computer {
	c.t.Helper()
	other := *c
	other.openSSL = filepath.Join(c.home, "openssl.cnf")
	const settings = `openssl_conf = settings
[settings]
ssl_conf = tls
[tls]
system_default = signatures
[signatures]
SignatureAlgorithms = ECDSA+SHA256
`
	if err := os.WriteFile(other.openSSL, []byte(settings), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return &other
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

func TestToolVerifiesTheServerAtTheAddressThatItUses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ listen, address string }{
		"of a private network":                       {"10.0.0.1:6674", "10.0.0.1:6674"},
		"of a private network with IPv6":             {"[fd00::1]:6674", "[fd00::1]:6674"},
		"when it listens on every IPv4 address":      {"0.0.0.0:6674", "10.0.0.1:6674"},
		"when it listens on every address":           {"[::]:6674", "10.0.0.1:6674"},
		"when it listens on every address, and IPv6": {"[::]:6674", "[fd00::1]:6674"},
		"of its own computer":                        {"127.0.0.1:6674", "127.0.0.1:6674"},
		"by the name of its own computer":            {"127.0.0.1:6674", "localhost:6674"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32", "fd00::1/128"}, "--listen", test.listen)
			c := newComputer(t).inNetworkOf(s)
			c.signInAt(test.address, s.token())
			c.curl(c.authority(), s.token(), test.address).checkShowsAdmin(t)
		})
	}
}

func TestToolWithoutMLDSAVerifiesTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)

	c.withoutMLDSA().curl(c.authority(), s.token(), s.address).checkShowsAdmin(t)
}

func TestToolVerifiesTheServerAtAnAddressThatAppearsLater(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServerInNetwork(nil, "--listen", "0.0.0.0:6674")
	c := newComputer(t).inNetworkOf(s)
	c.signInAt("127.0.0.1:6674", s.token())
	authority := c.authority()

	s.network.change("ip", "address", "add", "100.64.0.1/32", "dev", "lo")
	c.curl(authority, s.token(), "100.64.0.1:6674").checkShowsAdmin(t)
}

func TestToolVerifiesTheServerByTheHostsThatItWasGiven(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--host", "nori.example.com,203.0.113.7", "--host", "other.example.com")
	c.signIn(s)
	authority := c.authority()

	for _, host := range []string{"nori.example.com", "203.0.113.7", "other.example.com"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			// What leads there is not on the computer of the server, as with a NAT.
			newComputer(t).curl(authority, s.token(), host, "--connect-to", "::"+s.address).checkShowsAdmin(t)
		})
	}
	t.Run("and by no other", func(t *testing.T) {
		t.Parallel()
		r := newComputer(t).curl(authority, s.token(), "another.example.com", "--connect-to", "::"+s.address)
		if r.exitCode != curlRefuses {
			t.Errorf("curl exited with %d, want %d: %s", r.exitCode, curlRefuses, r.stderr)
		}
	})
}

func TestHostCanEndWithADot(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer("--host", "nori.example.com.")

	// Some tools accept a certificate with the dot in it, such as curl, and others
	// do not, such as those written in Go.
	certificate, err := x509.ParseCertificate(publicCertificates(t, s.address)[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := certificate.VerifyHostname("nori.example.com"); err != nil {
		t.Error(err)
	}
}

func TestServerRefusesWhatIsNotAHost(t *testing.T) {
	t.Parallel()
	for name, host := range map[string]string{
		"a port":            "nori.example.com:6674",
		"a URL":             "https://nori.example.com",
		"a space":           "my server",
		"a wildcard":        "*.example.com",
		"nothing in a list": "nori.example.com,",
		"two lines":         "nori.example.com\nother.example.com",
		"a mistyped IP":     "203.0.113.700",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", "server", "--listen", "127.0.0.1:0", "--host", host)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, "--host") {
				t.Errorf("printed %q, want it to mention --host", r.stderr)
			}
		})
	}
}

func TestGivingTheServerAHostKeepsWhoIsSignedIn(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	c.signIn(s)
	s.stop()
	c.startServer("--listen", s.address, "--host", "nori.example.com")

	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Errorf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestInstallingTheServerAgainKeepsItsHosts(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address, "--host", "nori.example.com", "--host", "203.0.113.7")
	c.installServer()
	c.signInAt(address, token)
	authority := c.authority()

	for _, host := range []string{"nori.example.com", "203.0.113.7"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			newComputer(t).curl(authority, token, host, "--connect-to", "::"+address).checkShowsAdmin(t)
		})
	}
}

func TestInstallingTheServerAgainReplacesItsHosts(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address, "--host", "nori.example.com")
	c.installServer("--host", "other.example.com")
	c.signInAt(address, token)
	authority := c.authority()

	c.curl(authority, token, "other.example.com", "--connect-to", "::"+address).checkShowsAdmin(t)
	if r := c.curl(authority, token, "nori.example.com", "--connect-to", "::"+address); r.exitCode != curlRefuses {
		t.Errorf("curl exited with %d for the host before, want %d: %s", r.exitCode, curlRefuses, r.stderr)
	}
}

func TestInstallingTheServerAgainCanTakeItsHostsAway(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address, "--host", "nori.example.com")
	c.installServer("--host", "")
	c.signInAt(address, token)

	r := c.curl(c.authority(), token, "nori.example.com", "--connect-to", "::"+address)
	if r.exitCode != curlRefuses {
		t.Errorf("curl exited with %d, want %d: %s", r.exitCode, curlRefuses, r.stderr)
	}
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
	// Every tool knows ECDSA, so none refuses the impostor for lack of ML-DSA.
	var stolen [][]byte
	for _, authority := range c.authorities() {
		stolen = append(stolen, authority.Raw)
	}
	i := startImpostor(t, "127.0.0.1:0", forgedCertificate(t, newECDSAKey(t), stolen...))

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
	certificate := forgedCertificate(t, newMLDSAKey(t), publicCertificates(t, s.address)...)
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

// authorities returns the certificates that nori ca prints for the person at the
// computer.
func (c *computer) authorities() []*x509.Certificate {
	c.t.Helper()
	content, err := os.ReadFile(c.authority())
	if err != nil {
		c.t.Fatal(err)
	}
	return parsePEM(c.t, string(content))
}

// parsePEM reads the certificates of a text that has nothing else.
func parsePEM(t *testing.T, text string) []*x509.Certificate {
	t.Helper()
	var certificates []*x509.Certificate
	for rest := []byte(text); len(rest) > 0; {
		block, after := pem.Decode(rest)
		if block == nil {
			t.Fatalf("%q is not a certificate in PEM", rest)
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		certificates, rest = append(certificates, certificate), after
	}
	return certificates
}

func TestCertificateAuthorityComesWithOneForToolsWithoutMLDSA(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	var got []x509.SignatureAlgorithm
	for _, certificate := range admin.authorities() {
		got = append(got, certificate.SignatureAlgorithm)
	}
	if want := []x509.SignatureAlgorithm{x509.MLDSA65, x509.ECDSAWithSHA256}; !slices.Equal(got, want) {
		t.Errorf("ca printed certificates signed with %v, want %v", got, want)
	}
}

func TestTokensHaveTheFingerprintOfTheAuthorityWithMLDSA(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(admin.authorities()[0].Raw))

	for name, token := range map[string]string{
		"an access token": s.token(),
		"a join token":    admin.addMachine().JoinToken,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if want := "nori_" + fingerprint + "_"; !strings.HasPrefix(token, want) {
				t.Errorf("the token is %q, want it to start with %q", token, want)
			}
		})
	}
}

func TestCertificateAuthorityInJSONIsTheOneInText(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--json")
	started := parseJSON(t, s.stdout.String())
	c.signInAt(started["address"], started["access_token"])
	text := c.nori("", "ca").stdout

	r := c.nori("", "ca", "--json")
	want := map[string]string{"fingerprint": started["fingerprint"], "certificates": text}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("ca answered %v, want %v", got, want)
	}
}

func TestCertificateAuthorityNeedsOnlyToRead(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	reader := newComputer(t)
	reader.signInAt(s.address, admin.createToken("reader", "read"))

	if r := reader.nori("", "ca"); r.exitCode != 0 {
		t.Errorf("ca exited with %d: %s", r.exitCode, r.stderr)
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
