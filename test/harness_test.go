// Package test drives the real nori command the way a person or a tool would,
// and checks only what they would see.
package test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const patience = 10 * time.Second

var (
	noriBinary   string
	raceReports  string // a nori built to detect data races writes them to files that start with this
	tokenPattern = regexp.MustCompile(`nori_\S+`)
	readyPattern = regexp.MustCompile(`(?m)^(?:Listening on |{.*"address":")([^"\s]+).*\n`)
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "nori-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)

	noriBinary, raceReports = filepath.Join(dir, "nori"), filepath.Join(dir, "race")
	flags, cgo := []string{"build"}, "CGO_ENABLED=0"
	if os.Getenv("NORI_TEST_RACE") != "" {
		flags, cgo = append(flags, "-race"), "CGO_ENABLED=1" // the race detector needs it
	}
	build := exec.Command("go", append(flags, "-o", noriBinary, "../cmd/nori")...)
	build.Env = append(os.Environ(), cgo)
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build nori: %v\n%s", err, out)
		return 1
	}

	code := m.Run()
	// A test can pass although its nori had a data race, so the reports decide.
	reports, err := filepath.Glob(raceReports + ".*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, report := range reports {
		found, err := os.ReadFile(report)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		fmt.Fprintf(os.Stderr, "nori had a data race:\n%s\n", found)
		code = 1
	}
	return code
}

// computer is where a person runs nori: a home directory of its own.
type computer struct {
	t    *testing.T
	home string
}

func newComputer(t *testing.T) *computer {
	t.Helper()
	return &computer{t: t, home: t.TempDir()}
}

// in is the same computer, for a subtest to use, so that a failure stops the
// subtest that failed and not the test around it.
func (c *computer) in(t *testing.T) *computer {
	t.Helper()
	return &computer{t: t, home: c.home}
}

func (c *computer) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, noriBinary, args...)
	// GORACE is for a nori built to detect data races: it reports them there.
	cmd.Env = []string{"HOME=" + c.home, "PATH=" + os.Getenv("PATH"), "GORACE=log_path=" + raceReports}
	return cmd
}

type result struct {
	stdout, stderr string
	exitCode       int
}

// nori runs a command to its end, with stdin as its input.
func (c *computer) nori(stdin string, args ...string) result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), patience)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := c.command(ctx, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &stdout, &stderr

	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) || ctx.Err() != nil {
		c.t.Fatalf("nori %s: %v\n%s", strings.Join(args, " "), errors.Join(err, ctx.Err()), stderr.String())
	}
	return result{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

// server is a running "nori server".
type server struct {
	t              *testing.T
	cmd            *exec.Cmd
	stdout, stderr output
	address        string
	exited         chan struct{}
}

// startServer starts a server on a free port of 127.0.0.1 and waits until it listens.
func (c *computer) startServer(args ...string) *server {
	c.t.Helper()
	return start(c.t, c.command(context.Background(),
		append([]string{"server", "--listen", "127.0.0.1:0"}, args...)...))
}

var ownAddresses atomic.Uint32

// ownAddress returns an address for a server that stops and starts again where
// it was. On 127.0.0.1, another test can take the port of the server in
// between. The whole of 127.0.0.0/8 is this computer, so each test gets an
// address of its own, where the server takes a free port. The tests of another
// run would have to share both the address and the port to be in the way.
func ownAddress() string {
	n := ownAddresses.Add(1)
	return fmt.Sprintf("127.%d.%d.%d:0", 1+os.Getpid()%254, n>>8&0xff, n&0xff)
}

// kill ends a command that a test may have ended already.
func kill(cmd *exec.Cmd) {
	cmd.Process.Kill() //nolint:errcheck // it fails only when the command has ended
}

func start(t *testing.T, cmd *exec.Cmd) *server {
	t.Helper()
	s := &server{t: t, cmd: cmd, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &s.stdout, &s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(s.exited)
		cmd.Wait() //nolint:errcheck // how the server ended is for stop to check
	}()
	t.Cleanup(func() { kill(cmd); <-s.exited })

	deadline := time.After(patience)
	for {
		if m := readyPattern.FindStringSubmatch(s.stdout.String()); m != nil {
			s.address = m[1]
			return s
		}
		select {
		case <-s.exited:
			t.Fatalf("server exited: %v\n%s", cmd.ProcessState, s.stderr.String())
		case <-deadline:
			t.Fatalf("server is not listening\n%s%s", s.stdout.String(), s.stderr.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// token is the access token the server printed when it started.
func (s *server) token() string {
	s.t.Helper()
	token := tokenPattern.FindString(s.stdout.String())
	if token == "" {
		s.t.Fatalf("server printed no access token:\n%s", s.stdout.String())
	}
	return token
}

// otherToken returns an access token that the server of token never created.
func otherToken(token string) string {
	last := "A"
	if strings.HasSuffix(token, last) {
		last = "B"
	}
	return token[:len(token)-1] + last
}

// signIn signs in to a server with the access token of its first start.
func (c *computer) signIn(s *server) {
	c.t.Helper()
	c.signInWith(s.token(), s)
}

func (c *computer) signInWith(token string, s *server) {
	c.t.Helper()
	if r := c.nori(token, "login", s.address); r.exitCode != 0 {
		c.t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
}

// stop ends the server the way a service manager does.
func (s *server) stop() {
	s.t.Helper()
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		s.t.Fatal(err)
	}
	select {
	case <-s.exited:
	case <-time.After(patience):
		s.t.Fatal("server did not stop")
	}
	if code := s.cmd.ProcessState.ExitCode(); code != 0 {
		s.t.Fatalf("server stopped with exit code %d\n%s", code, s.stderr.String())
	}
}

// output is a buffer that can be read while a process writes to it.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}
