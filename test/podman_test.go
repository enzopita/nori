package test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// usesPodman reports whether the tests can use the real Podman and systemd of
// the user who runs them.
func usesPodman() bool { return os.Getenv("NORI_TEST_PODMAN") != "" }

// podmanTests is how the names of those tests start, which is how mise run
// test:podman finds them.
const podmanTests = "TestPodman"

// checkPodman returns what keeps this computer from running the tests that use
// the real Podman and systemd.
func checkPodman() error {
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		// sudo does not say where the systemd of the user listens.
		if err := os.Setenv("XDG_RUNTIME_DIR", fmt.Sprintf("/run/user/%d", os.Getuid())); err != nil {
			return err
		}
	}
	if found, err := exec.Command(noriBinary, "doctor").CombinedOutput(); err != nil {
		return fmt.Errorf("the tests with the real Podman and systemd need a computer that is ready to run Nori, "+
			"and this is what nori doctor says of this one:\n\n%s\n"+
			"To leave this computer as it is, run them on a new virtual machine: mise run test:podman:machine", found)
	}
	return nil
}

// podmanMachine is the computer that runs the tests, with the Podman and the
// systemd of the user who runs them. What a test creates there has a name that
// starts with the one of the machine, and is gone when the test ends.
type podmanMachine struct {
	*computer
	name string
}

// newPodmanMachine returns the computer that runs the tests, for one of them.
// Others use it at the same time, and so can the user, so a test only looks at
// what it created.
func newPodmanMachine(t *testing.T) *podmanMachine {
	t.Helper()
	if !strings.HasPrefix(t.Name(), podmanTests) {
		t.Fatalf("the name of a test that uses the real Podman starts with %s, or no run includes it", podmanTests)
	}
	if !usesPodman() {
		t.Skip("mise run test:podman uses the real Podman and systemd")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	m := &podmanMachine{
		computer: &computer{t: t, home: home, path: os.Getenv("PATH"), real: true},
		name:     fmt.Sprintf("nori-test-%d-%d", os.Getpid(), time.Now().UnixNano()),
	}
	t.Cleanup(m.clean)
	return m
}

// run runs a program of the machine that the test needs to go on, and returns
// what it printed.
func (m *podmanMachine) run(command string, args ...string) string {
	m.t.Helper()
	output, err := m.try(command, args...)
	if err != nil {
		m.t.Fatal(err)
	}
	return output
}

// try works while the test cleans up as well, when its context has ended.
func (m *podmanMachine) try(command string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w\n%s%s", cmd, err, output, stderr.String())
	}
	return string(output), nil
}

// createImage creates a small image that can only run sh and sleep, and returns
// its name. It needs no registry.
func (m *podmanMachine) createImage() string {
	m.t.Helper()
	// Podman takes the name of an image for a container that does not exist.
	image := "localhost/" + m.name + "-image:latest"
	m.run("sh", "-c", `set -e
programs="$(command -v sh) $(command -v sleep)"
files=$({ printf '%s\n' $programs; ldd $programs | grep -o '/[^ :]*'; } | sort -u)
tar --create --dereference --absolute-names $files |
podman import --quiet - "$1"`, "sh", image)
	return image
}

// units is where the user puts the units of Quadlet.
func (m *podmanMachine) units() string {
	m.t.Helper()
	config, err := os.UserConfigDir()
	if err != nil {
		m.t.Fatal(err)
	}
	return filepath.Join(config, "containers", "systemd")
}

// startService starts a container as a service of the user, from a unit of
// Quadlet, and returns the name that both have. It says "started" and runs until
// something stops it.
func (m *podmanMachine) startService() string {
	m.t.Helper()
	unit := fmt.Sprintf(`[Container]
ContainerName=%s
Image=%s
Exec=sh -c "trap exit TERM; echo started; sleep infinity & wait"
`, m.name, m.createImage())
	if err := os.MkdirAll(m.units(), 0o700); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.units(), m.name+".container"), []byte(unit), 0o600); err != nil {
		m.t.Fatal(err)
	}
	m.run("systemctl", "--user", "daemon-reload")
	m.run("systemctl", "--user", "start", m.name)
	m.waitForStarts(1)
	return m.name
}

// waitForStarts waits until the service that startService started has said so
// this many times, and runs.
func (m *podmanMachine) waitForStarts(times int) {
	m.t.Helper()
	for deadline := time.Now().Add(patience); ; time.Sleep(50 * time.Millisecond) {
		log := m.journal(m.name)
		state := strings.TrimSpace(m.run("systemctl", "--user", "show", "--property=ActiveState", "--value", m.name))
		if strings.Count("\n"+log, "\nstarted\n") == times && state == "active" {
			return
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("the service is %s, and did not start %d times:\n%s", state, times, log)
		}
	}
}

// journal returns what a service of the user printed.
func (m *podmanMachine) journal(service string) string {
	m.t.Helper()
	return m.run("journalctl", "--user", "--unit", service, "--output", "cat", "--no-pager")
}

// leftovers lists what exists with the name of a machine in it: services,
// containers, images and units.
func (m *podmanMachine) leftovers(name string) string {
	m.t.Helper()
	found := m.run("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", name+"*") +
		m.run("podman", "ps", "--all", "--filter", "name="+name, "--format", "container {{.Names}}") +
		m.run("podman", "images", "--filter", "reference="+name+"*", "--format", "image {{.Repository}}")
	units, err := filepath.Glob(filepath.Join(m.units(), name+"*"))
	if err != nil {
		m.t.Fatal(err)
	}
	return found + strings.Join(units, "\n")
}

// clean removes what the test created. What does not exist is no failure,
// because the test can have ended at any point, so what is left decides.
func (m *podmanMachine) clean() {
	var problems []error
	try := func(command string, args ...string) {
		if _, err := m.try(command, args...); err != nil {
			problems = append(problems, err)
		}
	}
	try("systemctl", "--user", "stop", m.name)
	if err := os.RemoveAll(filepath.Join(m.units(), m.name+".container")); err != nil {
		problems = append(problems, err)
	}
	try("systemctl", "--user", "daemon-reload")
	try("systemctl", "--user", "reset-failed", m.name)
	try("podman", "rm", "--force", "--ignore", "--time", "0", m.name)
	try("podman", "rmi", "--force", "--ignore", "localhost/"+m.name+"-image")
	if left := m.leftovers(m.name); left != "" {
		m.t.Errorf("the test left this behind:\n%s\n%v", left, problems)
	}
}

// join runs an agent on the machine that joins the server of admin.
func (m *podmanMachine) join(admin *computer, name string) *process {
	m.t.Helper()
	return m.startAgent(append(admin.addMachine().arguments(m.t), "--name", name, "--data", m.t.TempDir())...)
}

// containerNamed returns what "nori container list" says of a container, or
// nothing if it does not show it. The computer can have others.
func (c *computer) containerNamed(name string) container {
	c.t.Helper()
	list := c.containers().Containers
	for i := range list {
		if list[i].Name == name {
			return list[i]
		}
	}
	return container{}
}

func TestPodmanContainerThatIsAServiceIsListed(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	service := m.startService()
	_, admin := startServerAndSignIn(t)
	m.join(admin, "web")

	got := admin.containerNamed(service)
	created, err := time.Parse(time.RFC3339, got.CreatedAt)
	if err != nil {
		t.Fatalf("the list has no such container: %v", err)
	}
	if age := time.Since(created); age < 0 || age > time.Minute {
		t.Errorf("the container was created %s ago", age)
	}
	got.CreatedAt = ""
	if want := (container{Machine: "web", Name: service, Image: "localhost/" + m.name + "-image:latest", State: "running", Kind: "unmanaged"}); got != want {
		t.Errorf("the list has %+v, want %+v", got, want)
	}
}

func TestPodmanContainerGoesOnRunningWithoutNori(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	service := m.startService()
	s, admin := startServerAndSignIn(t)
	agent := m.join(admin, "web")
	if state := admin.containerNamed(service).State; state != "running" {
		t.Fatalf("the container is %q before nori stops", state)
	}
	running := func() string {
		return m.run("podman", "container", "inspect", "--format", "{{.State.Status}} {{.State.Pid}} {{.State.StartedAt}}", service)
	}
	before := running()

	agent.stop()
	s.stop()
	if after := running(); after != before {
		t.Errorf("the container was %q, and is %q after nori stopped", before, after)
	}
}

func TestPodmanContainerIsListedAfterItsServiceRestarts(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	service := m.startService()
	_, admin := startServerAndSignIn(t)
	m.join(admin, "web")
	before := m.run("podman", "container", "inspect", "--format", "{{.Id}}", service)

	m.run("systemctl", "--user", "restart", service)
	m.waitForStarts(2) // according to its log
	if after := m.run("podman", "container", "inspect", "--format", "{{.Id}}", service); after == before {
		t.Errorf("the service still has the container %s", before)
	}
	if state := admin.containerNamed(service).State; state != "running" {
		t.Errorf("the container is %q in the list, want running", state)
	}
}

// failsVariable makes TestPodmanFailure fail, with the name for what it creates.
const failsVariable = "NORI_TEST_FAILS"

// TestPodmanFailure is only for the test below, which runs it apart.
func TestPodmanFailure(t *testing.T) {
	t.Parallel()
	name := os.Getenv(failsVariable)
	if name == "" {
		t.Skip("another test runs this one, to see it fail")
	}
	m := newPodmanMachine(t)
	m.name = name
	m.startService()
	t.Fatal("failed as asked, after " + m.leftovers(name))
}

func TestPodmanMachineIsCleanAfterATestFails(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	name := m.name + "-failure"
	failing := exec.Command(os.Args[0], "-test.run", "^TestPodmanFailure$")
	failing.Env = append(os.Environ(), failsVariable+"="+name)
	output, err := failing.CombinedOutput()
	if err == nil {
		t.Fatalf("the test did not fail:\n%s", output)
	}
	if created := "container " + name; !strings.Contains(string(output), created) {
		t.Fatalf("the test failed before it created the container:\n%s", output)
	}
	if left := m.leftovers(name); left != "" {
		t.Errorf("the test that failed left this behind:\n%s", left)
	}
}
