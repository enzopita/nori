// Command machines creates one virtual machine of each system that Nori is
// tested on, runs the tests of this package on them, and deletes them.
//
//	go run ./test/machines [flags of go test]
//
// With podman before the flags, and maybe a system, it runs instead, on one new
// machine, the tests that use the real Podman and systemd.
//
// It needs Multipass, and runs on every system that Multipass does. In WSL, it
// uses the Multipass of Windows.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/enzopita/nori/test/machines/addresses"
)

// images are what Multipass calls the systems that Nori is tested on.
var images = map[string]string{"debian": "trixie", "fedora": "fedora", "ubuntu": "26.04"}

// The tests read these from their environment.
const (
	runVariable       = "NORI_TEST_MACHINES"       // the run that the machines belong to
	directoryVariable = "NORI_TEST_MACHINES_FILES" // where the files of the run are
)

// Files of a run.
const (
	noriFile  = "nori"      // built for the machines
	keyFile   = "key"       // of a user who can sign in to the machines
	hostFile  = "host-key"  // of the machines, which each one proves to have
	relayFile = "relay.exe" // reaches the machines from WSL
)

func main() {
	os.Exit(run())
}

// run is apart from main because os.Exit skips what main defers.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	test, flags := testOnNewMachines, os.Args[1:]
	if len(flags) > 0 && flags[0] == "podman" {
		test, flags = testPodman, flags[1:]
	}
	if err := test(ctx, flags); err != nil {
		fmt.Fprintln(os.Stderr, "machines:", err)
		if errors.Is(err, addresses.ErrNone) {
			fmt.Fprintln(os.Stderr, `machines: see "When no machine gets an address" in docs/agents/virtual-machines.md`)
		}
		return 1
	}
	return 0
}

func testOnNewMachines(ctx context.Context, testFlags []string) (err error) {
	files, err := os.MkdirTemp("", "nori-machines-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(files)) }()
	keys, err := prepareFiles(ctx, files)
	if err != nil {
		return err
	}

	run, err := beginRun(ctx, len(images))
	if err != nil {
		return err
	}
	defer run.End()
	id := newRun()
	built := make(chan error, 1)
	go func() { built <- buildNori(ctx, filepath.Join(files, noriFile)) }()
	created, err := createMachines(ctx, run, id, keys)
	defer func() { err = errors.Join(err, deleteMachines(ctx, created)) }()
	if err := errors.Join(err, <-built); err != nil {
		return err
	}

	tests := exec.CommandContext(ctx, "go", append([]string{
		"test", "-count=1", "-v", "-timeout=90m", "github.com/enzopita/nori/test/machines",
	}, testFlags...)...)
	tests.Env = append(os.Environ(), runVariable+"="+id, directoryVariable+"="+files)
	tests.Stdout, tests.Stderr = os.Stdout, os.Stderr
	if err := tests.Run(); err != nil {
		return fmt.Errorf("the tests failed: %w", errors.Join(err, ctx.Err()))
	}
	return nil
}

// newRun returns a name for a run. Runs can overlap, and other people name their
// machines as they like.
func newRun() string { return strings.ToLower(rand.Text()[:10]) }

// prepareFiles creates what a run needs to reach its machines, and returns the part of
// their configuration that has the keys: the one of who can sign in, and the one that
// each machine proves to have.
func prepareFiles(ctx context.Context, files string) (string, error) {
	if onWSL() {
		if err := buildRelay(ctx, filepath.Join(files, relayFile)); err != nil {
			return "", err
		}
	}
	user, err := createKey(filepath.Join(files, keyFile))
	if err != nil {
		return "", err
	}
	host, err := createKey(filepath.Join(files, hostFile))
	if err != nil {
		return "", err
	}
	private, err := os.ReadFile(filepath.Join(files, hostFile))
	if err != nil {
		return "", err
	}
	return "ssh_authorized_keys:\n  - " + user +
		"ssh_keys:\n  ed25519_public: " + host +
		"  ed25519_private: |\n    " + strings.ReplaceAll(strings.TrimSpace(string(private)), "\n", "\n    ") + "\n", nil
}

// createKey creates a key for SSH, keeps its private half in a file, and returns the
// public one.
func createKey(path string) (string, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", err
	}
	authorized, err := ssh.NewPublicKey(public)
	if err != nil {
		return "", err
	}
	return string(ssh.MarshalAuthorizedKey(authorized)), nil
}

// buildNori builds nori for the machines, which have the architecture of this
// computer, as it is released.
func buildNori(ctx context.Context, path string) error {
	flags, err := releasedLinkerFlags()
	if err != nil {
		return err
	}
	return build(ctx, "linux", "build", "-trimpath", "-ldflags", flags, "-o", path, "github.com/enzopita/nori/cmd/nori")
}

// releasedLinkerFlags returns what the task of mise.toml that builds the released nori for
// this architecture gives to the linker. The task itself always writes to the same file, which
// two runs at the same time would share.
func releasedLinkerFlags() (string, error) {
	tasks, err := os.ReadFile("mise.toml")
	if err != nil {
		return "", err
	}
	released := regexp.MustCompile(`go build -trimpath -ldflags[ =]"?([^"\n]+?)"? -o dist/nori-linux-` + runtime.GOARCH + ` `)
	found := released.FindSubmatch(tasks)
	if found == nil {
		return "", fmt.Errorf("mise.toml has no task that builds nori for %s with flags for the linker", runtime.GOARCH)
	}
	return string(found[1]), nil
}

// build runs a command of Go that builds a program for a system.
func build(ctx context.Context, system string, args ...string) error {
	command := exec.CommandContext(ctx, "go", args...)
	command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+system, "GOARCH="+runtime.GOARCH)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", command, err, output)
	}
	return nil
}

// machinePrefix starts the names of the machines of every run.
const machinePrefix = "nori-test-"

func machineName(id, system string) string {
	return machinePrefix + id + "-" + system
}

// createMachines creates a machine of each system, the next one as soon as the one before has
// its address. It returns the ones that this run has to delete, also after a failure.
func createMachines(ctx context.Context, run *addresses.Run, id, keys string) ([]string, error) {
	var created []string
	var errs []error
	var creations []*creation
	for _, system := range slices.Sorted(maps.Keys(images)) {
		b := blueprint{machineName(id, system), images[system], run.Zone(), keys, 1}
		c, err := createMachine(ctx, run, b)
		if c != nil {
			created = append(created, b.name)
		}
		if err != nil {
			errs = append(errs, err)
			break
		}
		creations = append(creations, c)
	}
	if len(errs) == 0 {
		errs = append(errs, run.Use(ctx))
	}
	for _, c := range creations {
		errs = append(errs, c.wait())
	}
	return created, errors.Join(errs...)
}

// blueprint is what a machine is created from.
type blueprint struct {
	name  string
	image string
	zone  string // nothing if Multipass chooses it
	keys  string // as prepareFiles returns them
	size  int    // how many processors it has, and how many GB of memory
}

// creation is a machine that Multipass creates.
type creation struct {
	name   string
	ended  chan struct{} // closed once Multipass says how it went
	output []byte
	err    error
}

// wait waits until the machine is ready.
func (c *creation) wait() error {
	<-c.ended
	if c.err != nil {
		return fmt.Errorf("cannot create %s: %w\n%s", c.name, c.err, c.output)
	}
	return nil
}

// createMachine starts to create a machine, and returns once it has an address. It returns no
// creation if Multipass has none to delete.
func createMachine(ctx context.Context, run *addresses.Run, b blueprint) (*creation, error) {
	fmt.Printf("Creating %s. If this run is killed, delete it with: multipass delete --purge %[1]s\n", b.name)
	var c *creation
	err := run.Create(ctx, func() error {
		if c != nil {
			fmt.Println(b.name, "got no address, so it is created again")
			if err := deleteMachine(ctx, b.name); err != nil {
				return err
			}
		}
		var err error
		c, err = launch(ctx, b)
		return err
	})
	if errors.Is(err, addresses.ErrNone) {
		return c, fmt.Errorf("cannot create %s: %w", b.name, err)
	}
	if err != nil && strings.Contains(string(c.output), "already exists") {
		return nil, err
	}
	return c, err
}

// cloudConfig returns how a machine starts for the first time.
func (b blueprint) cloudConfig() string {
	config := "#cloud-config\n"
	if onHyperV() {
		config += keepAddress
	}
	return config + everyConfig + b.keys
}

// everyConfig is for every machine.
//
// Debian and Ubuntu update themselves each day, as soon as the clock of a new
// machine is right. That can restart systemd-networkd, which takes away the address
// in the private network, and it keeps apt busy. So the machines do not do it.
const everyConfig = `write_files:
  - path: /etc/apt/apt.conf.d/99-no-daily-updates
    content: APT::Periodic::Enable "0";
`

// keepAddress makes a machine keep its first address as a fixed one. Otherwise it would ask
// Windows for it again, together with all the others of its zone, whenever Windows cuts that.
// The initramfs of Ubuntu comes before this, and still asks once at each start. Elsewhere,
// Multipass can lose a machine that no longer asks.
const keepAddress = `bootcmd:
  - |
    [ ! -e /etc/keeps-address ] || exit 0
    while [ -z "$address" ] || [ -z "$dns" ]; do # Windows can cut the network just now
      sleep 0.2
      device=$(ip route show default | grep -o 'dev [^ ]*' | cut -c5-)
      gateway=$(ip route show default | grep -o 'via [^ ]*' | cut -c5-)
      address=$(ip -4 -o address show dev "$device" scope global | grep -o 'inet [^ ]*' | cut -c6-)
      dns=$(nmcli --get-values IP4.DNS device show "$device" || grep -h ^DNS= /run/systemd/netif/leases/* | cut -c5-)
    done
    if systemctl is-active --quiet NetworkManager; then
      connection=$(nmcli --get-values GENERAL.CONNECTION device show "$device")
      nmcli connection modify "$connection" ipv4.method manual ipv4.addresses "$address" \
        ipv4.gateway "$gateway" ipv4.dns "$dns"
      nmcli device reapply "$device"
    else
      file=$(basename /run/systemd/network/10-netplan-*.network)
      mkdir -p "/etc/systemd/network/$file.d"
      printf '[Network]\nDHCP=no\nAddress=%s\nGateway=%s\nDNS=%s\n' \
        "$address" "$gateway" "$dns" >"/etc/systemd/network/$file.d/keep-address.conf"
      systemctl restart systemd-networkd # networkctl reload does nothing before D-Bus runs
    fi
    touch /etc/keeps-address
`

// launch starts to create a machine. On Windows, it returns once the machine has an address, or
// addresses.ErrNone if that takes too long.
func launch(ctx context.Context, b blueprint) (*creation, error) {
	size := strconv.Itoa(b.size)
	args := []string{
		"launch", b.image, "--name", b.name, "--cpus", size, "--memory", size + "G", "--disk", "8G",
		"--timeout", "600", "--cloud-init", "-",
	}
	if b.zone != "" {
		args = append(args, "--zone", b.zone)
	}
	launching, giveUp := context.WithCancel(ctx)
	command := multipass(launching, args...)
	command.Stdin = strings.NewReader(b.cloudConfig())
	c := &creation{name: b.name, ended: make(chan struct{})}
	go func() {
		defer giveUp()
		defer close(c.ended)
		c.output, c.err = command.CombinedOutput()
	}()
	if !onHyperV() {
		return c, nil
	}
	err := awaitAddress(launching, b.name)
	if err == nil {
		return c, nil
	}
	giveUp()
	<-c.ended
	if errors.Is(err, addresses.ErrNone) {
		return c, err
	}
	err = c.wait() // Multipass ended before the machine had an address
	return c, err
}

// deleteMachines deletes machines that this run created, even if the run was
// interrupted.
func deleteMachines(ctx context.Context, names []string) error {
	errs := make([]error, len(names))
	var wait sync.WaitGroup
	for i, name := range names {
		wait.Go(func() { errs[i] = deleteMachine(ctx, name) })
	}
	wait.Wait()
	return errors.Join(errs...)
}

func deleteMachine(ctx context.Context, name string) error {
	ctx = context.WithoutCancel(ctx)
	var output []byte
	var err error
	// An interrupted creation goes on in Multipass, which can take a moment to
	// know the machine. What interrupts the run can interrupt this as well.
	for range 10 {
		attempt, cancel := context.WithTimeout(ctx, time.Minute)
		output, err = multipass(attempt, "delete", "--purge", name).CombinedOutput()
		cancel()
		if err == nil {
			fmt.Println("Deleted", name)
			return nil
		}
		time.Sleep(time.Second)
	}
	if strings.Contains(string(output), "does not exist") {
		return nil // it failed before Multipass created anything
	}
	return fmt.Errorf("cannot delete %s, so delete it with multipass delete --purge %[1]s: %w\n%s", name, err, output)
}
