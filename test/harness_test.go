// Package test drives the real nori command the way a person or a tool would,
// and checks only what they would see.
package test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// patience is how long a test waits for what takes much less.
var patience = longerWithRaces(10 * time.Second)

// longerWithRaces returns a time that a test waits at most. A nori that looks for data
// races needs several times as long for its work, and leaves no processor free.
func longerWithRaces(limit time.Duration) time.Duration {
	if looksForRaces() {
		return 3 * limit
	}
	return limit
}

// looksForRaces returns whether the nori of the tests stops at a data race.
func looksForRaces() bool { return os.Getenv("NORI_TEST_RACE") != "" }

var (
	noriBinary   string
	standIns     string // programs that every computer of a test finds before the real ones
	raceReports  string // a nori built to detect data races writes them to files that start with this
	tokenPattern = regexp.MustCompile(`nori_\S+`)
	readyPattern = regexp.MustCompile(`(?m)^(?:Listening on |{.*"address":")([^"\s]+).*\n`)
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == systemctlName {
		os.Exit(standInForSystemctl(os.Args[1:]))
	}
	if filepath.Base(os.Args[0]) == journalctlName {
		os.Exit(standInForJournalctl(os.Args[1:]))
	}
	if filepath.Base(os.Args[0]) == systemdCatName {
		os.Exit(standInForSystemdCat())
	}
	if filepath.Base(os.Args[0]) == appProgram {
		os.Exit(runAsApp(os.Args[1:]))
	}
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "nori-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)

	if standIns, err = createStandIns(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	noriBinary, raceReports = filepath.Join(dir, "nori"), filepath.Join(dir, "race")
	if testsRelease() {
		if noriBinary, err = filepath.Abs("../dist/nori-linux-" + runtime.GOARCH); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	} else if err := buildNori(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if usesPodman() {
		if err := checkPodman(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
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

// createStandIns creates the directory of the stand-ins.
func createStandIns(dir string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	standIns := filepath.Join(dir, "stand-ins")
	if err := os.Mkdir(standIns, 0o700); err != nil {
		return "", err
	}
	for _, name := range []string{systemctlName, journalctlName, systemdCatName} {
		if err := os.Symlink(self, filepath.Join(standIns, name)); err != nil {
			return "", err
		}
	}
	return standIns, nil
}

// testsRelease reports whether the tests drive the binary that mise run build
// made for this computer, which is the one that is released.
func testsRelease() bool { return os.Getenv("NORI_TEST_RELEASE") != "" }

// shortTimes are how long the nori that the tests build waits for an app or for the server.
// The released one, which the tests with the real Podman drive, waits as the guide says.
var shortTimes = map[string]string{
	"podman.readyTime":    "200ms", // instead of 10 seconds
	"podman.readyLimit":   "3s",    // instead of 2 minutes
	"podman.stableTime":   "2s",    // instead of 10 minutes
	"podman.checkLimit":   "4s",    // instead of 10 seconds
	"podman.startLimit":   startLimit.String(),
	"podman.stuckLimit":   stuckLimit.String(),
	"link.admissionLimit": admissionLimit.String(),
}

// startLimit is how long the first start of an app can take, instead of 15 minutes. It is
// more than any other test holds a start for.
const startLimit = 10 * time.Second

// stuckLimit is how long an operation tries again that cannot go on, instead of 15 minutes. It
// tries every 5 seconds, so it ends after 10.
const stuckLimit = 8 * time.Second

// admissionLimit is how long the server has to accept or refuse an agent, instead of 30
// seconds. It can need 5 to find out that another agent of the machine does not answer.
const admissionLimit = 10 * time.Second

// buildNori builds the binary that the tests drive otherwise.
func buildNori() error {
	var shorter strings.Builder
	for name, value := range shortTimes {
		fmt.Fprintf(&shorter, " -X github.com/enzopita/nori/internal/%s=%s", name, value)
	}
	flags, cgo := []string{"build", "-ldflags", shorter.String()}, "CGO_ENABLED=0"
	if looksForRaces() {
		flags, cgo = append(flags, "-race"), "CGO_ENABLED=1" // the race detector needs it
	}
	build := exec.Command("go", append(flags, "-o", noriBinary, "../cmd/nori")...)
	build.Env = append(os.Environ(), cgo)
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("build nori: %w\n%s", err, out)
	}
	return nil
}

// computer is where a person runs nori: a home directory of its own.
type computer struct {
	t       *testing.T
	home    string
	path    string   // where it finds programs
	binary  string   // the nori that it runs, or empty for the one of the tests
	network *network // the one that it is in, or nil for the one of the tests
	server  *server  // the one that its person signed in to last, or nil
	token   string   // the access token of its person there
	api     *tool    // asks that server without nori, or nil until something does
	openSSL string   // file with the settings of OpenSSL, or empty for the ones of the tests
	real    bool     // whether it is the one that runs the tests, as it is
}

func newComputer(t *testing.T) *computer {
	t.Helper()
	c := &computer{t: t, home: t.TempDir(), path: standIns + ":" + os.Getenv("PATH")}
	t.Cleanup(func() { checkNoSecretIn(t, c.home) }) // after everything on it stopped
	t.Cleanup(c.stopPrograms)
	t.Cleanup(c.stopServices)
	return c
}

// stopPrograms ends what nori leaves running on the computer when a test kills it, such as
// a stand-in for Podman in the middle of a download. It would write in the home of the
// computer while the test removes it.
func (c *computer) stopPrograms() {
	c.t.Helper()
	for end := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		left := c.programs()
		if len(left) == 0 {
			return
		}
		if time.Now().After(end) {
			c.t.Errorf("the programs %v of the computer did not end", left)
			return
		}
		for _, id := range left {
			syscall.Kill(id, syscall.SIGKILL) //nolint:errcheck // it fails only when the program has ended
		}
	}
}

// programs returns the IDs of the processes whose home is the one of the computer.
func (c *computer) programs() []int {
	c.t.Helper()
	processes, err := os.ReadDir("/proc")
	if err != nil {
		c.t.Fatal(err)
	}
	var found []int
	for _, process := range processes {
		id, err := strconv.Atoi(process.Name())
		if err != nil {
			continue // it is not a process
		}
		environment, err := os.ReadFile("/proc/" + process.Name() + "/environ")
		if err == nil && bytes.Contains(environment, []byte("HOME="+c.home+"\x00")) { // the other ones ended, or are of someone else
			found = append(found, id)
		}
	}
	return found
}

// in is the same computer, for a subtest to use, so that a failure stops the
// subtest that failed and not the test around it.
func (c *computer) in(t *testing.T) *computer {
	t.Helper()
	other := *c
	other.t, other.api = t, nil
	return &other
}

// bootName is the file of a computer with the ID that Linux gave to its last start, if
// that was after the computer that runs the tests started.
const bootName = "boot-id"

func (c *computer) command(ctx context.Context, args ...string) *exec.Cmd {
	command := append([]string{cmp.Or(c.binary, noriBinary)}, args...)
	if c.network != nil {
		// Only root can enter the network, and nori does not run as root.
		command = c.network.inside(append(asOrdinaryUser(), command...)...)
	}
	boot := filepath.Join(c.home, bootName)
	if _, err := os.Stat(boot); err == nil {
		command = append([]string{
			"unshare", "--user", "--map-current-user", "--keep-caps", "--mount", "sh", "-ec",
			`mount --bind "$1" /proc/sys/kernel/random/boot_id; shift; exec "$@"`, "sh", boot,
		}, command...)
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Env = []string{"HOME=" + c.home, "PATH=" + c.path}
	if c.real {
		cmd.Env = os.Environ()
	}
	// This is for a nori built to detect data races: it reports them there. By default, it
	// also sleeps for a second whenever it ends, in case another goroutine still finds one.
	cmd.Env = append(cmd.Env, "GORACE=atexit_sleep_ms=0 log_path="+raceReports)
	return cmd
}

type result struct {
	stdout, stderr string
	exitCode       int
}

// nori runs a command to its end, with stdin as its input.
func (c *computer) nori(stdin string, args ...string) result {
	c.t.Helper()
	return c.noriWithin(patience, stdin, args...)
}

// noriWithin is nori for a command that can take as long as the limit.
func (c *computer) noriWithin(limit time.Duration, stdin string, args ...string) result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), limit)
	defer cancel()

	searchForNewSecret(c.t, stdin, args)
	cmd := c.command(ctx, args...)
	cmd.Stdin = strings.NewReader(stdin)
	r := runToEnd(ctx, c.t, cmd)
	checkPrinted(c.t, args, r)
	return r
}

// runToEnd runs a command that was created with ctx, and fails the test if it
// does not end before ctx does.
func runToEnd(ctx context.Context, t *testing.T, cmd *exec.Cmd) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s did not end: %v\n%s", cmd, ctx.Err(), stderr.String())
	}
	if exit := new(exec.ExitError); err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s: %v", cmd, err)
	}
	return result{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

// process is a nori that runs until something stops it.
type process struct {
	t              *testing.T
	cmd            *exec.Cmd
	stdout, stderr output
	exited         chan struct{}
}

// server is a running "nori server".
type server struct {
	*process
	address string
	network *network // as the one of its computer
}

// startServer starts a server on a free port of 127.0.0.1 and waits until it listens.
func (c *computer) startServer(args ...string) *server {
	c.t.Helper()
	return c.startServerWith(append([]string{"server", "--listen", "127.0.0.1:0"}, args...)...)
}

// startServerWith starts a server with exactly these arguments, and waits until
// it listens.
func (c *computer) startServerWith(args ...string) *server {
	c.t.Helper()
	p := start(c.t, c.command(context.Background(), args...))
	return &server{process: p, address: p.waitFor(readyPattern)[1], network: c.network}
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

func start(t *testing.T, cmd *exec.Cmd) *process {
	t.Helper()
	p := &process{t: t, cmd: cmd, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &p.stdout, &p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.exited)
		cmd.Wait() //nolint:errcheck // how the process ended is for stop to check
	}()
	t.Cleanup(func() {
		kill(cmd)
		<-p.exited
		checkNoSecret(t, "what "+cmd.String()+" printed", []byte(p.stdout.String()), []byte(p.stderr.String()))
		if data, given := dataOf(cmd.Args); given {
			checkNoSecretIn(t, data)
		}
	})
	return p
}

// waitFor waits until the process prints what matches a pattern, and returns
// the match and its groups.
func (p *process) waitFor(pattern *regexp.Regexp) []string {
	p.t.Helper()
	deadline := time.After(patience)
	for {
		if m := pattern.FindStringSubmatch(p.stdout.String()); m != nil {
			return m
		}
		select {
		case <-p.exited:
			p.t.Fatalf("nori ended: %v\n%s", p.cmd.ProcessState, p.stderr.String())
		case <-deadline:
			p.t.Fatalf("nori did not print %s\n%s%s", pattern, p.stdout.String(), p.stderr.String())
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

// otherToken returns a token that the server of token never created.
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
	c.signInAt(s.address, token)
	c.server, c.token, c.api = s, token, nil
}

// signInAt signs in to the server at an address, which can be another than the
// one that the server says.
func (c *computer) signInAt(address, token string) {
	c.t.Helper()
	if r := c.nori(token, "login", address); r.exitCode != 0 {
		c.t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
}

func (p *process) signal(s syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		p.t.Fatal(err)
	}
}

// stop ends the process the way a service manager does.
func (p *process) stop() {
	p.t.Helper()
	p.signal(syscall.SIGTERM)
	if code := p.exitCode(); code != 0 {
		p.t.Fatalf("nori stopped with exit code %d\n%s", code, p.stderr.String())
	}
}

// exitCode waits for the process to end.
func (p *process) exitCode() int {
	p.t.Helper()
	select {
	case <-p.exited:
	case <-time.After(patience):
		p.t.Fatal("nori did not end")
	}
	return p.cmd.ProcessState.ExitCode()
}

// ended reports whether the process ended.
func (p *process) ended() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// waitUntil waits for a condition that a command can observe.
func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	waitAtMost(t, patience, what, condition)
}

// waitAtMost waits, as waitUntil does, for a condition that can take longer.
func waitAtMost(t *testing.T, limit time.Duration, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !condition(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting until %s", what)
		}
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

// freeAddress returns an address with a port that nothing uses, for a server
// that someone else starts. Nothing else uses the address either, so the port
// stays free.
func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", ownAddress())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}
