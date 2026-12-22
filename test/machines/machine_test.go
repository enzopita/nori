package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// patience is for what a machine with one processor takes its time to do, such
// as installing packages or starting again.
const patience = 3 * time.Minute

// machines are the ones of this run, one of each system. The tests share them,
// and find them as the test before left them.
var machines []*machine

func TestMain(m *testing.M) {
	id := os.Getenv(runVariable)
	if id == "" {
		fmt.Println("skipped: mise run test:machines creates the virtual machines that these tests need")
		return
	}
	for system := range images {
		machine := &machine{system: system, name: machineName(id, system)}
		if err := machine.prepareToTest(); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", machine.name, err)
			os.Exit(1)
		}
		machines = append(machines, machine)
	}
	os.Exit(m.Run())
}

// onEach runs a test on every machine at the same time.
func onEach(t *testing.T, test func(*testing.T, *machine)) {
	t.Helper()
	for _, m := range machines {
		t.Run(m.system, func(t *testing.T) {
			t.Parallel()
			test(t, m)
		})
	}
}

// machine is a virtual machine that this run created.
type machine struct {
	system     string // a key of images
	name       string // what Multipass calls it
	connection *ssh.Client
}

// prepareToTest connects to the machine, and copies there what the tests use.
func (m *machine) prepareToTest() error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := m.connect(ctx); err != nil {
		return err
	}
	for source, command := range map[string]string{
		filepath.Join(os.Getenv(directoryVariable), noriFile): "sudo install /dev/stdin /usr/local/bin/nori",
		"../../scripts/prepare-machine.sh":                    "cat >prepare-machine.sh",
	} {
		content, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if r, err := m.execute(ctx, command, bytes.NewReader(content), nil); err != nil || r.exitCode != 0 {
			return fmt.Errorf("cannot copy %s: %w\n%s", source, err, r.stderr)
		}
	}
	return nil
}

// connect waits until the machine lets this run sign in. Its address can change
// each time it starts.
func (m *machine) connect(ctx context.Context) error {
	key, err := os.ReadFile(filepath.Join(os.Getenv(directoryVariable), keyFile))
	if err != nil {
		return err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return err
	}
	config := &ssh.ClientConfig{
		User: "ubuntu", // Multipass gives this user to every system
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		// The machine is new, on a network inside this computer, and gets no secret.
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	for {
		address, err := m.address(ctx)
		if err == nil {
			m.connection, err = ssh.Dial("tcp", net.JoinHostPort(address, "22"), config)
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cannot sign in: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// address returns the address that the other machines reach this one at.
func (m *machine) address(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "multipass", "info", "--format", "json", m.name).Output()
	if err != nil {
		return "", fmt.Errorf("multipass info: %w", err)
	}
	var answer struct {
		Info map[string]struct {
			IPv4 []string `json:"ipv4"`
		} `json:"info"`
	}
	if err := json.Unmarshal(output, &answer); err != nil {
		return "", fmt.Errorf("multipass info: %w", err)
	}
	addresses := answer.Info[m.name].IPv4
	if len(addresses) == 0 {
		return "", errors.New("it has no address yet")
	}
	return addresses[0], nil // the ones of container networks follow
}

type result struct {
	stdout, stderr string
	exitCode       int
}

// execute runs a command to its end, as a user who can use sudo. With a
// terminal, it types the answer there instead.
func (m *machine) execute(ctx context.Context, command string, stdin, terminal io.Reader) (result, error) {
	session, err := m.connection.NewSession()
	if err != nil {
		return result{}, err
	}
	defer session.Close()
	var stdout, stderr bytes.Buffer
	session.Stdin, session.Stdout, session.Stderr = stdin, &stdout, &stderr
	if terminal != nil {
		session.Stdin = terminal
		if err := session.RequestPty("xterm", 40, 200, nil); err != nil {
			return result{}, err
		}
	}
	defer context.AfterFunc(ctx, func() { session.Close() })()

	err = session.Run(command)
	var exit *ssh.ExitError
	if err != nil && !errors.As(err, &exit) || ctx.Err() != nil {
		return result{}, fmt.Errorf("%s: %w\n%s%s", command, errors.Join(err, ctx.Err()), stdout.String(), stderr.String())
	}
	r := result{stdout: stdout.String(), stderr: stderr.String()}
	if exit != nil {
		r.exitCode = exit.ExitStatus()
	}
	return r, nil
}

// run runs a shell command as a user who can use sudo.
func (m *machine) run(t *testing.T, command string) result {
	t.Helper()
	return m.runWith(t, command, nil, nil)
}

func (m *machine) runWith(t *testing.T, command string, stdin, terminal io.Reader) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	r, err := m.execute(ctx, command, stdin, terminal)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// must runs a shell command that the test needs to go on, and returns what it
// printed.
func (m *machine) must(t *testing.T, command string) string {
	t.Helper()
	r := m.run(t, command)
	if r.exitCode != 0 {
		t.Fatalf("%s exited with %d\n%s%s", command, r.exitCode, r.stdout, r.stderr)
	}
	return r.stdout
}

// nori runs a nori command as the user nori.
func (m *machine) nori(t *testing.T, args ...string) result {
	t.Helper()
	return m.run(t, "sudo -iu nori nori "+strings.Join(args, " "))
}

// prepare leaves the machine ready to run Nori, whatever the tests before did.
func (m *machine) prepare(t *testing.T) result {
	t.Helper()
	r := m.run(t, "sudo sh prepare-machine.sh --yes")
	if r.exitCode != 0 {
		t.Fatalf("the script exited with %d\n%s%s", r.exitCode, r.stdout, r.stderr)
	}
	return r
}

// restart starts the machine again, and waits until it lets this run sign in.
func (m *machine) restart(t *testing.T) {
	t.Helper()
	const boot = "cat /proc/sys/kernel/random/boot_id"
	before := m.must(t, boot)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	m.execute(ctx, "sudo systemctl reboot", nil, nil) //nolint:errcheck // the machine can end the connection before it answers
	for {
		m.connection.Close()
		if err := m.connect(ctx); err != nil {
			t.Fatal(err)
		}
		// Until it stops, the machine from before still answers.
		if r, err := m.execute(ctx, boot, nil, nil); err == nil && r.stdout != before {
			return
		}
		time.Sleep(time.Second)
	}
}

// waitUntil waits for something that a command can observe.
func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !condition(); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting until %s", what)
		}
	}
}

// state lists what the script and nori doctor could change on a machine.
func (m *machine) state(t *testing.T) []string {
	t.Helper()
	return strings.Split(m.must(t, `
sudo find /etc /home /root /usr/local /var/lib/systemd/linger -name containers -prune -o -printf '%p %m %u %g %s %C@\n'
dpkg-query --show
getent passwd
cat /proc/sys/net/ipv4/ip_unprivileged_port_start
timedatectl show --property=NTP
systemctl list-units --no-legend --plain 'user@*' | cut -d' ' -f1`), "\n")
}

// wantSameState fails the test if the machine changed since a state.
func (m *machine) wantSameState(t *testing.T, before []string) {
	t.Helper()
	after := m.state(t)
	for _, line := range after {
		if !slices.Contains(before, line) {
			t.Errorf("the machine has this, and did not before: %s", line)
		}
	}
	for _, line := range before {
		if !slices.Contains(after, line) {
			t.Errorf("the machine had this before, and does not now: %s", line)
		}
	}
}
