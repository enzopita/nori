package test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	name     string
	projects []string // the IDs of the ones whose apps the machine has
	data     string   // directory of the agent, once it joined
	logins   []string // the registries where the user has a login of the test

	changedServices []string // the ones of apps that the test changes without Nori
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

// in returns the same machine for a subtest, which fails on its own.
func (m *podmanMachine) in(t *testing.T) *podmanMachine {
	t.Helper()
	other := *m
	other.computer = m.computer.in(t)
	return &other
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

// useIptables makes the Podman of the user write the rules of the firewall with
// iptables, as people who also have Docker are told to do. The other tests that run
// get it too, and have to work with either.
func (m *podmanMachine) useIptables() {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.podmanSettings()), 0o700); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(m.podmanSettings(), []byte("[network]\nfirewall_driver = \"iptables\"\n"), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

// podmanSettings is the file with what the test changes of the Podman of the user.
func (m *podmanMachine) podmanSettings() string {
	m.t.Helper()
	return filepath.Join(filepath.Dir(m.units()), "containers.conf.d", m.name+".conf")
}

// holdSettings is the file that makes systemd wait before it starts an app of the test.
func (m *podmanMachine) holdSettings() string {
	m.t.Helper()
	return filepath.Join(m.servicesFolder(), appPrefix+".service.d", m.name+".conf")
}

// servicesFolder is where the user puts the units of systemd, and the changes to them.
func (m *podmanMachine) servicesFolder() string {
	m.t.Helper()
	return filepath.Join(filepath.Dir(filepath.Dir(m.units())), "systemd", "user")
}

// changesOf lists where someone can change the service of an app besides its unit.
func (m *podmanMachine) changesOf(service string) []string {
	m.t.Helper()
	services := m.servicesFolder()
	return []string{
		filepath.Join(m.units(), service+".container.d"),
		filepath.Join(services, service+".service"),
		filepath.Join(services, service+".service.d"),
		filepath.Join(services+".control", service+".service.d"),
	}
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

// leftovers lists what the test created and the machine still has: services,
// containers, images, networks, volumes, units, the settings of its registry, of Podman
// and of services, and logins.
func (m *podmanMachine) leftovers() string {
	m.t.Helper()
	name := m.name
	found := m.run("systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", name+"*") +
		m.run("podman", "ps", "--all", "--filter", "name="+name, "--format", "container {{.Names}}") +
		m.run("podman", "images", "--filter", "reference="+name+"*", "--format", "image {{.Repository}}") +
		m.run("podman", "network", "ls", "--filter", "name="+name, "--format", "network {{.Name}}") +
		m.run("podman", "volume", "ls", "--filter", "name="+name, "--format", "volume {{.Name}}")
	patterns := []string{filepath.Join(m.units(), name+"*"), m.registrySettings(), m.podmanSettings(), m.holdSettings()}
	for _, service := range m.changedServices {
		patterns = append(patterns, m.changesOf(service)...)
	}
	for _, pattern := range patterns {
		files, err := filepath.Glob(pattern)
		if err != nil {
			m.t.Fatal(err)
		}
		for _, file := range files {
			found += "file " + file + "\n"
		}
	}
	for _, image := range m.images() {
		found += "image " + image + "\n"
	}
	for _, registry := range m.logins {
		if _, err := m.try("podman", "login", "--get-login", registry); err == nil {
			found += "login " + registry + "\n"
		}
	}
	for _, project := range m.projects {
		found += m.traces(project)
	}
	return found
}

// filesOf returns the folder of the machine with the config files of an app, which its
// unit names.
func (m *podmanMachine) filesOf(unit string) string {
	return filepath.Join(m.home, ".local", "share", "nori-apps", strings.TrimPrefix(unit, appPrefix))
}

// traces lists what Nori created on the machine for the project with an ID: units, with
// the config files of their apps, containers, networks,
// volumes and secrets.
func (m *podmanMachine) traces(project string) string {
	m.t.Helper()
	found := m.run("podman", "ps", "--all", "--filter", "label=nori.project="+project, "--format", "container {{.Names}}") +
		m.run("podman", "network", "ls", "--filter", "label=nori.project="+project, "--format", "network {{.Name}}")
	for _, volume := range m.volumesOf(project) {
		found += "volume " + volume + "\n"
	}
	for _, unit := range m.unitsOf(project) {
		found += "unit " + unit + "\n"
		if _, err := os.Stat(m.filesOf(unit)); err == nil {
			found += "files " + m.filesOf(unit) + "\n"
		}
	}
	for _, secret := range m.secretsOf(project) {
		found += "secret " + secret + "\n"
	}
	return found
}

// secretsOf returns the names of the secrets that Nori created for the apps of a
// project, in order. Podman does not show the labels in the list, and orders it anew each time.
func (m *podmanMachine) secretsOf(project string) []string {
	m.t.Helper()
	var found []string
	for id := range strings.FieldsSeq(m.run("podman", "secret", "ls", "--quiet")) {
		text, err := m.try("podman", "secret", "inspect", "--format", `{{index .Spec.Labels "nori.project"}} {{.Spec.Name}}`, id)
		if err != nil {
			continue // another test removed it
		}
		if of, name, _ := strings.Cut(strings.TrimSpace(text), " "); of == project {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

// volumesOf returns the names of the volumes that the machine has for a project.
func (m *podmanMachine) volumesOf(project string) []string {
	m.t.Helper()
	return strings.Fields(m.run("podman", "volume", "ls", "--filter", "label=nori.project="+project, "--format", "{{.Name}}"))
}

// unitsOf returns the names of the units that Nori wrote for the apps of a project.
func (m *podmanMachine) unitsOf(project string) []string {
	m.t.Helper()
	files, err := filepath.Glob(filepath.Join(m.units(), appPrefix+"*.container"))
	if err != nil {
		m.t.Fatal(err)
	}
	var found []string
	for _, file := range files {
		content, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue // another test removed it
		}
		if err != nil {
			m.t.Fatal(err)
		}
		if strings.Contains(string(content), "nori.project="+project+"\n") {
			found = append(found, strings.TrimSuffix(filepath.Base(file), ".container"))
		}
	}
	return found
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
	services := []string{m.name}
	for _, project := range m.projects {
		services = append(services, m.unitsOf(project)...)
	}
	files := []string{m.registrySettings(), m.podmanSettings(), m.holdSettings()}
	for _, unit := range services[1:] {
		files = append(files, m.filesOf(unit))
	}
	for _, service := range services {
		try("systemctl", "--user", "stop", service)
		files = append(files, filepath.Join(m.units(), service+".container"), filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), service+".errors"))
	}
	for _, service := range m.changedServices {
		files = append(files, m.changesOf(service)...)
		try("systemctl", "--user", "revert", service+".service")
	}
	for _, file := range files {
		if err := os.RemoveAll(file); err != nil {
			problems = append(problems, err)
		}
	}
	// Only the last test that holds a start can remove the folder, which is empty then.
	holds.Lock()
	if err := os.Remove(filepath.Dir(m.holdSettings())); err != nil {
		problems = append(problems, err)
	}
	holds.Unlock()
	try("systemctl", "--user", "daemon-reload")
	for _, service := range services[1:] {
		try("systemctl", "--user", "reset-failed", service)
	}
	try("systemctl", "--user", "reset-failed", m.name)
	try("podman", "rm", "--force", "--ignore", "--time", "0", m.name)
	try("podman", "rmi", "--force", "--ignore", "localhost/"+m.name+"-image")
	for _, image := range m.images() {
		try("podman", "rmi", "--force", "--ignore", image)
	}
	for _, project := range m.projects {
		try("podman", "network", "rm", "--force", "nori-project-"+project)
		for _, volume := range m.volumesOf(project) {
			try("podman", "volume", "rm", volume)
		}
		for _, secret := range m.secretsOf(project) {
			try("podman", "secret", "rm", "--ignore", secret)
		}
	}
	try("podman", "network", "rm", "--force", m.name)
	for _, registry := range m.logins {
		try("podman", "logout", registry)
	}
	if left := m.leftovers(); left != "" {
		m.t.Errorf("the test left this behind:\n%s\n%v", left, problems)
	}
}

// join runs an agent on the machine that joins the server of admin, as web.
func (m *podmanMachine) join(admin *computer) *process {
	m.t.Helper()
	m.data = m.t.TempDir()
	return m.startAgent(append(admin.addMachine().arguments(m.t), "--name", "web", "--data", m.data)...)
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
	m.join(admin)

	got := admin.containerNamed(service)
	created, err := time.Parse(time.RFC3339, got.CreatedAt)
	if err != nil {
		t.Fatalf("the list has no such container: %v", err)
	}
	age := time.Since(created)
	if age < 0 {
		t.Errorf("the container was created in %s, want it in the past", -age)
	}
	if age > time.Minute {
		t.Errorf("the container was created %s ago, want at most %s", age, time.Minute)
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
	agent := m.join(admin)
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
	m.join(admin)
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
	takenRanges.Store(255) // the test that runs this one counts from the other end
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	file := admin.personFile("x", "x", 0o600) + ":/x"
	if r := admin.createApp("blog/web", "--image", image, "--volume", "data:/data", "-e", "SECRET=\uffff", "--file", file); r.exitCode != 0 {
		t.Fatal(r.stderr)
	}
	t.Fatalf("failed as asked, with the project %s, after\n%s", m.projects[0], m.leftovers())
}

func TestPodmanMachineIsCleanAfterATestFails(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	failed := &podmanMachine{computer: m.computer, name: m.name + "-failure"}
	failing := exec.Command(os.Args[0], "-test.run", "^TestPodmanFailure$")
	failing.Env = append(os.Environ(), failsVariable+"="+failed.name)
	output, err := failing.CombinedOutput()
	if err == nil {
		t.Fatalf("the test did not fail:\n%s", output)
	}
	project := regexp.MustCompile(`failed as asked, with the project (\w+)`).FindSubmatch(output)
	if project == nil {
		t.Fatalf("the test failed before it created everything:\n%s", output)
	}
	failed.projects = []string{string(project[1])}
	for _, created := range []string{
		"container " + failed.name, "container " + appPrefix, "network nori-project-", "volume " + volumePrefix, "unit " + appPrefix, "secret " + appPrefix, "image localhost/" + failed.name, "image [0-9a-f]{64}\\n",
	} {
		if !regexp.MustCompile(created).Match(output) {
			t.Errorf("the test did not create a %s:\n%s", created, output)
		}
	}
	if left := failed.leftovers(); left != "" {
		t.Errorf("the test that failed left this behind:\n%s", left)
	}
	// Without the unit of its app, nothing says whose a folder with config files is.
	folder := regexp.MustCompile(`(?m)^\s*files (.+)$`).FindSubmatch(output)
	if folder == nil {
		t.Fatalf("the test did not create config files:\n%s", output)
	}
	if _, err := os.Stat(string(folder[1])); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the test that failed left %s behind: %v", folder[1], err)
	}
}
