package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// machines are the ones of this run, one of each system. The tests share them,
// and find them as the test before left them.
var machines []*machine

// pair are the two machines of what happens between machines.
var pair []*machine

// installNori is the command that the guide gives to install nori, for the file
// that the tests copy to the machines.
var installNori string

func readInstallCommand() (string, error) {
	guide, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		return "", err
	}
	command := regexp.MustCompile(`(?m)^sudo install nori-linux-amd64 (.+)$`).FindSubmatch(guide)
	if command == nil {
		return "", errors.New("the guide does not say how to install nori")
	}
	return "sudo install nori " + string(command[1]), nil
}

func TestMain(m *testing.M) {
	id := os.Getenv(runVariable)
	if id == "" {
		fmt.Println("skipped: mise run test:machines creates the virtual machines that these tests need")
		return
	}
	var err error
	if installNori, err = readInstallCommand(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for i, system := range slices.Sorted(maps.Keys(images)) {
		m := &machine{system: system, name: machineName(id, system), private: privateAddress(id, i+1), files: os.Getenv(directoryVariable)}
		machines = append(machines, m)
		if system == "debian" || system == "ubuntu" {
			pair = append(pair, m)
		}
	}
	if err := atOnce(machines, (*machine).prepareToTest); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// atOnce does something on some machines at the same time, and waits for all of
// them.
func atOnce(on []*machine, do func(*machine) error) error {
	errs := make([]error, len(on))
	var wait sync.WaitGroup
	for i, m := range on {
		wait.Go(func() {
			if err := do(m); err != nil {
				errs[i] = fmt.Errorf("%s: %w", m.name, err)
			}
		})
	}
	wait.Wait()
	return errors.Join(errs...)
}

// privateAddress returns the address of a machine in the private network of a
// run. Runs can overlap on one computer, so each has a network of its own, in
// the range that Tailscale uses.
func privateAddress(id string, number int) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("100.%d.%d.%d", 64+sum[0]%64, sum[1], number)
}

// onEach runs a test on every machine at the same time.
func onEach(t *testing.T, test func(*testing.T, *machine)) {
	t.Helper()
	runOn(t, machines, test)
}

// runOn runs a test on some machines at the same time.
func runOn(t *testing.T, some []*machine, test func(*testing.T, *machine)) {
	t.Helper()
	for _, m := range some {
		t.Run(m.system, func(t *testing.T) {
			t.Parallel()
			test(t, m)
		})
	}
}

// step does a part of a test on both machines of the pair at the same time, and
// waits for them. The test goes on only if it worked.
func step(t *testing.T, name string, do func(*testing.T, *machine)) {
	t.Helper()
	if !t.Run(name, func(t *testing.T) { runOn(t, pair, do) }) {
		t.FailNow()
	}
}

// prepareToTest connects to the machine, and copies there what the tests use.
func (m *machine) prepareToTest() error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := m.connect(ctx); err != nil {
		return err
	}
	if err := m.surviveKernelPanics(ctx); err != nil {
		return err
	}
	for source, command := range map[string]string{
		filepath.Join(m.files, noriFile):   "cat >nori && " + installNori,
		"../../scripts/prepare-machine.sh": "cat >prepare-machine.sh",
	} {
		if err := m.copyFile(ctx, source, command); err != nil {
			return err
		}
	}
	if err := m.useMirror(ctx); err != nil {
		return err
	}
	return m.joinPrivateNetwork(ctx)
}

// useMirror makes Podman look for the images of Docker Hub in a public copy of it
// first. Docker Hub allows an address 100 downloads per hour, for all the runs of
// this computer together, and TestAppsComeBack alone makes 21.
func (m *machine) useMirror(ctx context.Context) error {
	const directory = "/etc/containers/registries.conf.d"
	r, err := m.execute(ctx, "sudo mkdir -p "+directory+" && sudo tee "+directory+"/99-mirror.conf >/dev/null", strings.NewReader(`[[registry]]
location = "docker.io"
[[registry.mirror]]
location = "mirror.gcr.io"
`), nil)
	if err != nil {
		return fmt.Errorf("cannot use a mirror of Docker Hub: %w", err)
	}
	if r.exitCode != 0 {
		return fmt.Errorf("cannot use a mirror of Docker Hub: exited with %d: %s", r.exitCode, r.stderr)
	}
	return nil
}

// surviveKernelPanics makes the machine start again when its kernel panics, which
// Linux does not do by itself. In Multipass for Windows, the kernel of Ubuntu
// 26.04 (7.0.0-48) panics in about 1 of 100 starts, less than a second after it
// begins and before it has a network. Multipass does not notice: it goes on
// saying that the machine runs, without an address. The first start of a machine
// comes before this, so createMachine deals with that one.
func (m *machine) surviveKernelPanics(ctx context.Context) error {
	if m.system != "ubuntu" {
		return nil
	}
	r, err := m.execute(ctx, "sudo tee /etc/default/grub.d/99-panic.cfg >/dev/null && sudo update-grub",
		strings.NewReader(`GRUB_CMDLINE_LINUX_DEFAULT="$GRUB_CMDLINE_LINUX_DEFAULT panic=1"`+"\n"), nil)
	if err != nil {
		return fmt.Errorf("cannot change how the kernel starts: %w", err)
	}
	if r.exitCode != 0 {
		return fmt.Errorf("cannot change how the kernel starts: exited with %d: %s", r.exitCode, r.stderr)
	}
	return nil
}

// joinPrivateNetwork gives the machine its address in the private network, now
// and each time it starts. The address appears late, as the one of a VPN can,
// so that the services of the users have started before. Multipass can cut the
// network of a new machine for some seconds, and then it has no route.
func (m *machine) joinPrivateNetwork(ctx context.Context) error {
	unit := `[Unit]
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'sleep 5; until ip route show default | grep -q dev; do sleep 1; done; ip address replace ` + m.private + `/24 dev "$$(ip route show default | grep -o "dev [^ ]*" | cut -c5-)"'

[Install]
WantedBy=multi-user.target
`
	const file = "/etc/systemd/system/private-network.service"
	r, err := m.execute(ctx, "sudo tee "+file+" >/dev/null && sudo systemctl enable --quiet --now private-network",
		strings.NewReader(unit), nil)
	if err != nil {
		return fmt.Errorf("cannot join the private network: %w", err)
	}
	if r.exitCode != 0 {
		return fmt.Errorf("cannot join the private network: exited with %d: %s", r.exitCode, r.stderr)
	}
	return nil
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

// deletedAtTheEnd deletes a file of the machines once the test ends, because the tests after it
// use the same machines.
func deletedAtTheEnd(t *testing.T, on []*machine, file string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if err := atOnce(on, func(m *machine) error {
			_, err := m.execute(ctx, "sudo rm -f "+file, nil, nil)
			return err
		}); err != nil {
			t.Error(err)
		}
	})
}

// restart starts the machine again, and waits until it lets this run sign in.
func (m *machine) restart(t *testing.T) {
	t.Helper()
	m.restartWith(t, "sudo systemctl reboot")
}

// losePower starts the machine again as after a loss of power: nothing stops, and
// what is not on the disk yet is lost. Take it for a test about what is on the disk,
// such as an image that was just downloaded. A test in which Podman changes
// containers when the power goes needs losePowerExceptOnFedora.
func (m *machine) losePower(t *testing.T) {
	t.Helper()
	m.restartWith(t, "echo b | sudo tee /proc/sysrq-trigger")
}

// losePowerExceptOnFedora is losePower for a test that needs Podman afterwards, and
// in which commands of Podman write when the power goes. Fedora only restarts.
//
// After a loss of power, the btrfs of Fedora can bring back a journal that SQLite had
// deleted, and SQLite then writes the old pages of it over the newer database. That
// can damage the database of Podman, which fails at everything from then on, so the
// test would fail now and then for a reason that is not Nori. It happened with Linux
// 7.2.11 and 7.3.10, to plain SQLite as well, and never on the ext4 of Debian and
// Ubuntu.
func (m *machine) losePowerExceptOnFedora(t *testing.T) {
	t.Helper()
	if m.system != "fedora" {
		m.losePower(t)
		return
	}
	t.Log("fedora restarts instead of losing power")
	m.restart(t)
}

// turnOff cuts the power of the machine until turnOn, or until the test ends.
func (m *machine) turnOff(t *testing.T) {
	t.Helper()
	// Without a name, Multipass would stop the machine of a person.
	if output, err := multipass(t.Context(), "stop", "--force", m.name).CombinedOutput(); err != nil {
		t.Fatalf("cannot turn off %s: %v\n%s", m.name, err, output)
	}
	m.connection.Close()
	m.isOff = true
	t.Cleanup(func() {
		if !m.isOff {
			return
		}
		if err := m.start(); err != nil {
			t.Error(err)
		}
	})
}

func (m *machine) turnOn(t *testing.T) {
	t.Helper()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
}

// start turns the machine on, and waits until it lets this run sign in. It works while a
// test cleans up as well, when its context has ended.
func (m *machine) start() error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if output, err := multipass(ctx, "start", m.name).CombinedOutput(); err != nil {
		return fmt.Errorf("cannot turn on %s: %w\n%s", m.name, err, output)
	}
	m.isOff = false
	return m.connect(ctx)
}

func (m *machine) restartWith(t *testing.T, command string) {
	t.Helper()
	const boot = "cat /proc/sys/kernel/random/boot_id"
	before := m.must(t, boot)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	m.execute(ctx, command, nil, nil) //nolint:errcheck // the machine can end the connection before it answers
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
	waitAtMost(t, patience, what, condition)
}

// waitAtMost waits, as waitUntil does, for what has to happen in less time.
func waitAtMost(t *testing.T, limit time.Duration, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !condition(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting until %s", what)
		}
	}
}

// state lists what the script and nori doctor could change on a machine.
func (m *machine) state(t *testing.T) []string {
	t.Helper()
	return strings.Split(m.must(t, `
sudo find /etc /home /root /usr/local /var/lib/dnf /var/lib/systemd/linger -name containers -prune -o -printf '%p %m %u %g %s %C@\n'
dpkg-query --show || rpm --query --all | sort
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
