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
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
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
		if errors.Is(err, errNoAddress) {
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
	publicKey, err := prepareFiles(ctx, files)
	if err != nil {
		return err
	}

	zone, err := chooseZone(ctx, len(images))
	if err != nil {
		return err
	}
	id := newRun()
	built := make(chan error, 1)
	go func() { built <- buildNori(ctx, filepath.Join(files, noriFile)) }()
	created, err := createMachines(ctx, id, zone, publicKey)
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

// prepareFiles creates what a run needs to reach its machines, and returns the
// key that lets it sign in to them.
func prepareFiles(ctx context.Context, files string) (string, error) {
	if onWSL() {
		if err := buildRelay(ctx, filepath.Join(files, relayFile)); err != nil {
			return "", err
		}
	}
	return createKey(filepath.Join(files, keyFile))
}

// createKey creates a key to sign in to the machines, keeps its private half in
// a file, and returns the public one.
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
// computer.
func buildNori(ctx context.Context, path string) error {
	return build(ctx, "linux", "build", "-trimpath", "-o", path, "github.com/enzopita/nori/cmd/nori")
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

// createMachines creates a machine of each system, all at the same time. It
// returns the ones that this run has to delete, also after a failure.
func createMachines(ctx context.Context, id, zone, publicKey string) ([]string, error) {
	type creation struct {
		name    string
		created bool
		err     error
	}
	creations := make(chan creation)
	for system, image := range images {
		go func() {
			name := machineName(id, system)
			created, err := createMachine(ctx, blueprint{name, image, zone, publicKey, 1})
			creations <- creation{name, created, err}
		}()
	}
	var created []string
	var errs []error
	for range images {
		c := <-creations
		if c.created {
			created = append(created, c.name)
		}
		errs = append(errs, c.err)
	}
	return created, errors.Join(errs...)
}

// blueprint is what a machine is created from.
type blueprint struct {
	name      string
	image     string
	zone      string // nothing if Multipass chooses it
	publicKey string // of who can sign in
	size      int    // how many processors it has, and how many GB of memory
}

// createMachine reports whether Multipass may have created the machine, which
// it also does before it fails.
//
// A machine that gets no address is created again, because the kernel can panic
// in the first start too, as surviveKernelPanics says. It hardly does so twice,
// so after that the fault is of the service that gives the addresses.
func createMachine(ctx context.Context, b blueprint) (bool, error) {
	fmt.Printf("Creating %s. If this run is killed, delete it with: multipass delete --purge %[1]s\n", b.name)
	output, err := launch(ctx, b)
	if errors.Is(err, errNoAddress) {
		fmt.Println(b.name, "got no address, so it is created again")
		if err := deleteMachine(ctx, b.name); err != nil {
			return true, err
		}
		output, err = launch(ctx, b)
	}
	if err != nil {
		taken := strings.Contains(string(output), "already exists")
		return !taken, fmt.Errorf("cannot create %s: %w\n%s", b.name, err, output)
	}
	return true, nil
}

// cloudConfig is how a machine starts for the first time. The key of who can sign
// in comes at its end.
//
// Debian and Ubuntu update themselves each day, as soon as the clock of a new
// machine is right. That can restart systemd-networkd, which takes away the address
// in the private network, and it keeps apt busy. So the machines do not do it.
const cloudConfig = `#cloud-config
write_files:
  - path: /etc/apt/apt.conf.d/99-no-daily-updates
    content: APT::Periodic::Enable "0";
ssh_authorized_keys:
  - `

// launch creates a machine, waits until it is ready, and returns what Multipass
// said.
func launch(ctx context.Context, b blueprint) ([]byte, error) {
	size := strconv.Itoa(b.size)
	args := []string{
		"launch", b.image, "--name", b.name, "--cpus", size, "--memory", size + "G", "--disk", "8G",
		"--timeout", "600", "--cloud-init", "-",
	}
	if b.zone != "" {
		args = append(args, "--zone", b.zone)
	}
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	if onHyperV() {
		go func() {
			if err := awaitAddress(ctx, b.name); err != nil {
				giveUp(err)
			}
		}()
	}
	command := multipass(ctx, args...)
	command.Stdin = strings.NewReader(cloudConfig + b.publicKey)
	output, err := command.CombinedOutput()
	if err != nil && errors.Is(context.Cause(ctx), errNoAddress) {
		return output, errNoAddress
	}
	return output, err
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
