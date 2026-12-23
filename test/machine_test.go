package test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// newMachine returns a computer with a stand-in for Podman, which answers what
// the real one of this version does.
func newMachine(t *testing.T, podmanVersion string) *computer {
	t.Helper()
	m := newComputer(t)
	m.installPodman(podmanVersion)
	return m
}

func (c *computer) installPodman(version string) {
	c.t.Helper()
	bin := filepath.Join(c.home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		c.t.Fatal(err)
	}
	script := `#!/bin/sh
` + imageFunctions + `
echo "$*" >>"$HOME/asked-of-podman"
[ ! -e "$HOME/podman.sh" ] || . "$HOME/podman.sh"
case "$*" in
--version) echo "podman version ` + version + `" ;;
"ps --all --quiet") ;;
"ps --all --format json")
	[ -e "$HOME/containers.sh" ] && . "$HOME/containers.sh"
	cat "$HOME/containers.json" 2>/dev/null || echo "[]" ;;
` + podmanForImages + `
` + podmanForApps + `
*) echo "Error: the stand-in for podman does not know: $*" >&2; exit 125 ;;
esac
`
	// An agent can be running the one from before, which this never changes halfway.
	path := filepath.Join(bin, "podman")
	if err := os.WriteFile(path+".new", []byte(script), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		c.t.Fatal(err)
	}
	c.path = bin + ":" + standIns + ":" + os.Getenv("PATH")
}

// addedMachine is what "nori machine add" answers to a tool.
type addedMachine struct {
	Command   string `json:"command"`
	JoinToken string `json:"join_token"`
	Warning   string `json:"warning"`
}

func (c *computer) addMachine() addedMachine {
	c.t.Helper()
	r := c.nori("", "machine", "add", "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("machine add exited with %d: %s", r.exitCode, r.stderr)
	}
	var added addedMachine
	if err := json.Unmarshal([]byte(r.stdout), &added); err != nil {
		c.t.Fatalf("machine add printed %q: %v", r.stdout, err)
	}
	return added
}

// flags returns the ones that the command to run on the machine gives to its
// agent.
func (m addedMachine) flags(t *testing.T) []string {
	t.Helper()
	flags, found := strings.CutPrefix(m.Command, "nori agent install ")
	if !found {
		t.Fatalf("%q does not install the agent", m.Command)
	}
	return strings.Fields(flags)
}

// arguments returns what makes nori join the machine as the command does, with
// an agent that the test runs itself instead of a service.
func (m addedMachine) arguments(t *testing.T) []string {
	t.Helper()
	return append([]string{"agent"}, m.flags(t)...)
}

var connectedPattern = regexp.MustCompile(`(?m)^(?:.* is connected to |{.*"server":").*\n`)

// startAgent starts an agent, and waits until it is connected to its server.
func (c *computer) startAgent(args ...string) *process {
	c.t.Helper()
	p := start(c.t, c.command(context.Background(), args...))
	p.waitFor(connectedPattern)
	return p
}

// join adds a machine as the person signed in on admin, and runs an agent on
// this computer that joins it.
func (c *computer) join(admin *computer, name string) *process {
	c.t.Helper()
	return c.startAgent(append(admin.addMachine().arguments(c.t), "--name", name)...)
}

// machine is what "nori machine list" says about one machine.
type machine struct {
	Name          string    `json:"name"`
	Online        bool      `json:"online"`
	LastSeen      time.Time `json:"last_seen"`
	Architecture  string    `json:"architecture"`
	PodmanVersion string    `json:"podman_version"`
	Refusal       *refusal  `json:"refusal"`
}

// refusal is what the list says of an agent that the server refused.
type refusal struct {
	ID         string   `json:"id"`
	Reason     string   `json:"reason"`
	Operations []string `json:"operations"`
}

func (c *computer) machines() []machine {
	c.t.Helper()
	r := c.nori("", "machine", "list", "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("machine list exited with %d: %s", r.exitCode, r.stderr)
	}
	var list struct {
		Machines []machine `json:"machines"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil {
		c.t.Fatalf("machine list printed %q: %v", r.stdout, err)
	}
	return list.Machines
}

func TestMachineIsListedAfterItRunsTheCommand(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}

	newMachine(t, "5.4.2").startAgent(admin.addMachine().arguments(t)...)

	list := admin.machines()
	if len(list) != 1 {
		t.Fatalf("the server has the machines %+v, want 1", list)
	}
	if list[0].Name != host {
		t.Errorf("the machine is named %q, want %q", list[0].Name, host)
	}
	if list[0].Architecture != runtime.GOARCH {
		t.Errorf("the machine has the architecture %q, want %s", list[0].Architecture, runtime.GOARCH)
	}
	if list[0].PodmanVersion != "5.4.2" {
		t.Errorf("the machine has Podman %q, want 5.4.2", list[0].PodmanVersion)
	}
}

func TestMachinesAreListedByName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")
	newMachine(t, "5.7.0-rc1").join(admin, "db-1").stop()
	admin.waitForMachine("web", true)
	admin.waitForMachine("db-1", false)

	r := admin.nori("", "machine", "list")
	want := regexp.MustCompile("^" +
		"NAME  STATUS   LAST SEEN             ARCHITECTURE  PODMAN\n" +
		`db-1  offline  \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ  ` + fmt.Sprintf("%-12s", runtime.GOARCH) + "  5.7.0-rc1\n" +
		"web   online   now                   " + fmt.Sprintf("%-12s", runtime.GOARCH) + "  5.4.2\n$")
	if !want.MatchString(r.stdout) {
		t.Errorf("machine list printed:\n%s\nwant it to match:\n%s%s", r.stdout, want, r.stderr)
	}
}

func TestMachineListIsEmptyBeforeAnyMachineJoins(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	if r := admin.nori("", "machine", "list", "--json"); r.stdout != `{"machines":[]}`+"\n" {
		t.Errorf("machine list --json printed %q: %s", r.stdout, r.stderr)
	}
}

func TestAnyAccessTokenListsTheMachines(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)

	if got := len(assistant.machines()); got != 1 {
		t.Errorf("a read access token sees %d machines, want 1", got)
	}
}

func TestMachineAddPrintsTheCommandToRun(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	r := admin.nori("", "machine", "add")
	command := regexp.MustCompile(`(?m)^  nori agent install --server (\S+) --join-token nori_\S+$`).FindStringSubmatch(r.stdout)
	if command == nil {
		t.Fatalf("machine add printed no command to run:\n%s%s", r.stdout, r.stderr)
	}
	if command[1] != s.address {
		t.Errorf("the command joins the server at %s, want %s", command[1], s.address)
	}
}

func TestUsedJoinTokenIsRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	command := admin.addMachine().arguments(t)
	newMachine(t, "5.4.2").startAgent(append(command, "--name", "web")...)

	r := newMachine(t, "5.4.2").nori("", append(command, "--name", "other")...)
	if r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitUnauthenticated)
	}
	if !strings.Contains(r.stderr, "refused the join token") {
		t.Errorf("printed %q, want it to blame the join token", r.stderr)
	}
	if got := len(admin.machines()); got != 1 {
		t.Errorf("the server has %d machines, want 1", got)
	}
}

func TestJoinTokenWorksForOneHour(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		minutes int
		joins   bool
	}{
		"before the hour ends": {58, true},
		"after an hour":        {60, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, data := newComputer(t), t.TempDir()
			s := admin.startServer("--data", data, "--listen", ownAddress())
			admin.signIn(s)
			command := admin.addMachine().arguments(t)

			// No command makes time pass, so this moves the join token back in it.
			s.stop()
			changeData(t, data, `UPDATE join_tokens SET expires_at = expires_at - ?`, test.minutes*60)
			admin.startServer("--data", data, "--listen", s.address)

			m := newMachine(t, "5.4.2")
			if test.joins {
				m.startAgent(command...)
				return
			}
			if r := m.nori("", command...); r.exitCode != exitUnauthenticated {
				t.Errorf("the agent exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
			}
		})
	}
}

func TestJoinTokenOfARevokedAccessTokenIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	leaked := newComputer(t)
	leaked.signInWith(admin.createToken("leaked", "admin"), s)
	command := leaked.addMachine().arguments(t)
	admin.nori("", "token", "revoke", "leaked")

	if r := newMachine(t, "5.4.2").nori("", command...); r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
	}
}

func TestAgentSendsNothingToAnImpostor(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	joinToken := admin.addMachine().JoinToken

	for name, certificate := range map[string]tls.Certificate{
		"with a certificate of its own":           forgedCertificate(t, newMLDSAKey(t)),
		"with the certificates of the server too": forgedCertificate(t, newMLDSAKey(t), publicCertificates(t, s.address)...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startImpostor(t, "127.0.0.1:0", certificate)
			r := newMachine(t, "5.4.2").nori("", "agent", "--server", i.listener.Addr().String(), "--join-token", joinToken)
			if r.exitCode != exitUntrusted {
				t.Errorf("the agent exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
			}
			i.checkReceivedNothing(t)
		})
	}
}

// files returns what each file that the process has open leads to. A socket is
// one of them.
func (p *process) files() map[string]bool {
	p.t.Helper()
	dir := fmt.Sprintf("/proc/%d/fd", p.cmd.Process.Pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		p.t.Fatal(err)
	}
	files := map[string]bool{}
	for _, entry := range entries {
		// A file can be closed since it was listed.
		if target, err := os.Readlink(filepath.Join(dir, entry.Name())); err == nil {
			files[target] = true
		}
	}
	return files
}

// ownSockets returns the sockets of the process, among those that the tables
// with these names list in a state.
func (p *process) ownSockets(state string, tables ...string) []socket {
	p.t.Helper()
	own := p.files()
	return slices.DeleteFunc(p.sockets(tables...), func(s socket) bool {
		if s.state != state || !own[s.file()] {
			return true
		}
		own[s.file()] = false // the kernel can list a socket again while others come and go
		return false
	})
}

// ports returns the addresses at which a process can be reached.
func (p *process) ports() []string {
	p.t.Helper()
	var ports []string
	for _, s := range append(p.ownSockets(listens, "tcp", "tcp6"), p.ownSockets(unconnected, "udp", "udp6")...) {
		ports = append(ports, s.address)
	}
	return ports
}

func TestAgentThatJoinedKeepsOneConnection(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")

	if open := agent.ownSockets(connected, "tcp", "tcp6"); len(open) != 1 {
		t.Errorf("the agent has %d connections, want 1: %v", len(open), open)
	}
}

func TestAgentOpensNoPort(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")

	if ports := agent.ports(); len(ports) != 0 {
		t.Errorf("the agent can be reached at %v", ports)
	}
	// The server shows that a port would have been seen.
	if ports := s.ports(); !slices.Equal(ports, []string{s.address}) {
		t.Errorf("the server can be reached at %v, want %s", ports, s.address)
	}
}

func TestMachineAddWarnsWhenOtherMachinesCannotReachTheServer(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	r := admin.nori("", "machine", "add")
	if !strings.HasPrefix(r.stderr, "Warning: ") {
		t.Errorf("printed %q, want a warning", r.stderr)
	}
	for _, part := range []string{"listens only on " + s.address, "other machines cannot reach it", "nori server install --listen "} {
		if !strings.Contains(r.stderr, part) {
			t.Errorf("printed %q, want it to say %q", r.stderr, part)
		}
	}
}

func TestMachineAddWarnsInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	r := admin.nori("", "machine", "add", "--json")
	if parseJSON(t, r.stdout)["warning"] == "" {
		t.Errorf("no warning in %s", r.stdout)
	}
	if r.stderr != "" {
		t.Errorf("printed %q besides the JSON", r.stderr)
	}
}

// inNetworkOf puts the computer in the network of a server.
func (c *computer) inNetworkOf(s *server) *computer {
	c.network = s.network
	return c
}

func TestMachineJoinsAcrossANetwork(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32"}, "--listen", "10.0.0.1:6674")
	admin := newComputer(t).inNetworkOf(s)
	admin.signIn(s)

	newMachine(t, "5.4.2").inNetworkOf(s).join(admin, "web")
	if got := len(admin.machines()); got != 1 {
		t.Errorf("the server has %d machines, want 1", got)
	}
}

func TestMachineAddDoesNotWarnAboutAnAddressThatOtherMachinesReach(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32"}, "--listen", "10.0.0.1:6674")
	admin := newComputer(t).inNetworkOf(s)
	admin.signIn(s)

	if warning := admin.addMachine().Warning; warning != "" {
		t.Errorf("machine add warned: %s", warning)
	}
}

func TestMachineAddWarnsWhenTheAddressMeansEachComputer(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServerInNetwork(nil, "--listen", "[::]:6674")
	for _, address := range []string{"0.0.0.0:6674", "[::]:6674", "127.0.0.1:6674", "[::1]:6674"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			admin := newComputer(t).inNetworkOf(s)
			if r := admin.nori(s.token(), "login", address); r.exitCode != 0 {
				t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
			}
			if warning := admin.addMachine().Warning; !strings.Contains(warning, "cannot reach the server at "+address) {
				t.Errorf("machine add warned %q, want it to say that other machines cannot reach %s", warning, address)
			}
		})
	}
}

func TestAuditLogShowsHowMachinesJoined(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)
	start := len(admin.auditLog())

	assistant.nori("", "machine", "add")
	command := admin.addMachine().arguments(t)
	newMachine(t, "5.4.2").startAgent(append(command, "--name", "web")...)
	newMachine(t, "5.4.2").nori("", append(command, "--name", "again")...)
	newMachine(t, "5.4.2").nori("", append(admin.addMachine().arguments(t), "--name", "web")...)
	newMachine(t, "5.4.2").nori("", "agent", "--server", s.address, "--join-token", otherToken(command[len(command)-1]))

	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "assistant", Action: "add-machine", Result: "denied"},
		{User: "admin", AccessTokenName: "first", Action: "add-machine", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "join-machine", Target: "web", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "join-machine", Result: "denied"}, // used already
		{User: "admin", AccessTokenName: "first", Action: "add-machine", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "join-machine", Target: "web", Result: "denied"}, // name taken
		{Action: "join-machine", Result: "denied"},                                                         // unknown join token
	})
}

func TestMachineThatFailsToJoinKeepsTheJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "taken")

	for name, test := range map[string]struct {
		change  func(m *computer)
		args    []string
		message string
	}{
		"because its name is taken":        {args: []string{"--name", "taken"}, message: "already has this name"},
		"because its name is unclear":      {args: []string{"--name", "my web"}, message: "cannot be the name of a machine"},
		"because it cannot keep its key":   {args: []string{"--data", "/proc/nori"}, message: "/proc/nori"},
		"because it has no Podman":         {change: func(m *computer) { m.path = m.home }, message: "cannot run Podman"},
		"because its Podman is not Podman": {change: func(m *computer) { m.installPodman("latest") }, message: "version of Podman"},
		"because its Podman lists nothing": {change: func(m *computer) { m.podmanAnswersWith("echo broken >&2; exit 125") }, message: "what the machine already has"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := admin.in(t).addMachine().arguments(t)
			m := newMachine(t, "5.4.2")
			if test.change != nil {
				test.change(m)
			}
			r := m.nori("", append(command, test.args...)...)
			if r.exitCode != exitFailure {
				t.Errorf("the agent exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, test.message) {
				t.Errorf("printed %q, want it to say %q", r.stderr, test.message)
			}

			m.installPodman("5.4.2")
			m.podmanAnswersWith("")
			m.startAgent(append(command, "--name", strings.ReplaceAll(name, " ", "-"))...)
		})
	}
}

func TestJoinedMachineConnectsAgainWithoutAJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()

	m.startAgent("agent")
}

func TestListShowsThePodmanVersionThatTheMachineHasNow(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	m.installPodman("6.0.1")
	m.startAgent("agent")

	// The agent says that it is connected before the server writes the version.
	waitUntil(t, "the list shows the new version", func() bool {
		return admin.machines()[0].PodmanVersion == "6.0.1"
	})
}

func TestMachineDoesNotJoinTwice(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()

	r := m.nori("", append(admin.addMachine().arguments(t), "--name", "other")...)
	if r.exitCode != exitFailure {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitFailure)
	}
	if !strings.Contains(r.stderr, "already joined") {
		t.Errorf("printed %q, want it to say that the machine already joined", r.stderr)
	}
	if got := len(admin.machines()); got != 1 {
		t.Errorf("the server has %d machines, want 1", got)
	}
}

func TestAgentNeedsToJoinFirst(t *testing.T) {
	t.Parallel()
	r := newMachine(t, "5.4.2").nori("", "agent")
	if r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitUnauthenticated)
	}
	if !strings.Contains(r.stderr, "nori machine add") {
		t.Errorf("printed %q, want it to say how to join", r.stderr)
	}
}

func TestAgentAnswersInJSON(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").startAgent(append(admin.addMachine().arguments(t), "--name", "web", "--json")...)

	got := parseJSON(t, agent.stdout.String())
	if got["name"] != "web" {
		t.Errorf("the agent says that the machine is %q, want web", got["name"])
	}
	if got["server"] != s.address {
		t.Errorf("the agent says that it is connected to %q, want %s", got["server"], s.address)
	}
}

func TestJoinTokenDoesNotOpenTheAPI(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	response := newTool(t, s).call(http.MethodGet, "/api/v1/machines", "Bearer "+admin.addMachine().JoinToken)
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("the server answered %s to a join token", response.Status)
	}
}

func TestAccessTokenDoesNotJoinAMachine(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	r := newMachine(t, "5.4.2").nori("", "agent", "--server", s.address, "--join-token", s.token())
	if r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
	}
}

// certificateRequest is how a machine asks for the certificate of its key.
func certificateRequest(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	request, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// joinRequest is what an agent sends to join, for a tool that acts as one.
func joinRequest(t *testing.T, change func(request map[string]any)) (crypto.Signer, *bytes.Buffer) {
	t.Helper()
	key := newMLDSAKey(t)
	request := map[string]any{
		"name": "web", "architecture": "amd64", "podman_version": "5.4.2",
		"certificate_request": certificateRequest(t, key),
	}
	change(request)
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return key, bytes.NewBuffer(body)
}

// joinByHand joins a machine as the person signed in on the computer, without an
// agent, and returns the certificate of the machine with its key.
func (c *computer) joinByHand(s *server, name string) tls.Certificate {
	c.t.Helper()
	key, body := joinRequest(c.t, func(r map[string]any) { r["name"] = name })
	response := newTool(c.t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+c.addMachine().JoinToken, body)
	var joined struct {
		Certificate []byte `json:"certificate"`
	}
	if err := json.NewDecoder(response.Body).Decode(&joined); err != nil {
		c.t.Fatal(err)
	}
	if len(joined.Certificate) == 0 {
		c.t.Fatalf("the server answered %s without a certificate", response.Status)
	}
	return tls.Certificate{Certificate: [][]byte{joined.Certificate}, PrivateKey: key}
}

func TestJoinedMachineCannotPoseAsTheServer(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	certificate := admin.joinByHand(s, "web")
	certificate.Certificate = append(certificate.Certificate, publicCertificates(t, s.address)...)

	i := startImpostor(t, "127.0.0.1:0", certificate)
	if r := newComputer(t).nori(s.token(), "login", i.listener.Addr().String()); r.exitCode != exitUntrusted {
		t.Errorf("login exited with %d, want %d: %s", r.exitCode, exitUntrusted, r.stderr)
	}
	i.checkReceivedNothing(t)
}

// unclearJoins are requests to join that do not say clearly which machine asks.
var unclearJoins = map[string]func(request map[string]any){
	"in its name":                func(r map[string]any) { r["name"] = "web\x1b[2J" },
	"in its architecture":        func(r map[string]any) { r["architecture"] = "\x1b[2J" },
	"in its version of Podman":   func(r map[string]any) { r["podman_version"] = "5\x1b[2J" },
	"in its certificate request": func(r map[string]any) { r["certificate_request"] = []byte("web") },
}

func TestServerRefusesAMachineThatIsNotDescribedClearly(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	for name, change := range unclearJoins {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, body := joinRequest(t, change)
			response := newTool(t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+admin.in(t).addMachine().JoinToken, body)
			if response.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("the server answered %s", response.Status)
			}
		})
	}
}

func TestServerRefusesAMachineWithoutMLDSA(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	_, body := joinRequest(t, func(r map[string]any) { r["certificate_request"] = certificateRequest(t, newECDSAKey(t)) })
	response := newTool(t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+admin.addMachine().JoinToken, body)
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the server answered %s", response.Status)
	}
}

func TestCertificateOfAMachineIsSignedWithMLDSA(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	certificate, err := x509.ParseCertificate(admin.joinByHand(s, "web").Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if certificate.SignatureAlgorithm != x509.MLDSA65 {
		t.Errorf("the certificate is signed with %v, want %v", certificate.SignatureAlgorithm, x509.MLDSA65)
	}
}

func TestAuditLogShowsMachinesThatAreNotDescribedClearly(t *testing.T) {
	t.Parallel()
	for name, change := range unclearJoins {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			joinToken := admin.addMachine().JoinToken
			start := len(admin.auditLog())
			_, body := joinRequest(t, change)
			newTool(t, s).send(http.MethodPost, "/api/v1/join", "Bearer "+joinToken, body)

			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "join-machine", Result: "denied"},
			})
		})
	}
}

func TestMachineThatWaitsWhileItsJoinTokenIsUsedIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	added := admin.addMachine()
	start := len(admin.auditLog())
	_, body := joinRequest(t, func(r map[string]any) { r["name"] = "late" })

	got := newTool(t, s).postWhile("/api/v1/join", "Bearer "+added.JoinToken, body.String(), func() {
		newMachine(t, "5.4.2").startAgent(append(added.arguments(t), "--name", "web")...)
	})
	if want := "401 Unauthorized"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "join-machine", Target: "web", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "join-machine", Target: "late", Result: "denied"},
	})
}

// Someone can run the command again before the first one has ended.
func TestSecondAgentDoesNotUndoWhatTheFirstOneJoined(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	command := admin.addMachine().arguments(t)
	m := newMachine(t, "5.4.2")

	// The second one has seen that the machine did not join, and then waits for
	// its Podman until the first one joined.
	slow := *m
	slow.path = filepath.Join(m.home, "slow") + ":" + os.Getenv("PATH")
	asked, answer := filepath.Join(m.home, "asked"), filepath.Join(m.home, "answer")
	script := fmt.Sprintf("#!/bin/sh\ntouch %s\nuntil [ -e %s ]; do sleep 0.01; done\nexec %s \"$@\"\n", asked, answer, filepath.Join(m.home, "bin", "podman"))
	if err := os.Mkdir(filepath.Join(m.home, "slow"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.home, "slow", "podman"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	second := start(t, slow.command(context.Background(), command...))
	waitUntil(t, "the second agent asks its Podman", func() bool {
		_, err := os.Stat(asked)
		return err == nil
	})
	first := m.startAgent(command...)
	if err := os.WriteFile(answer, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := second.exitCode(); code != exitUnauthenticated {
		t.Errorf("the second agent exited with %d, want %d: %s", code, exitUnauthenticated, second.stderr.String())
	}

	first.stop()
	m.startAgent("agent")
}

// agentFile is where a machine keeps the key of its agent.
func (c *computer) agentFile() string {
	return filepath.Join(c.home, ".local", "share", "nori-agent", "agent.json")
}

func (c *computer) replaceAgentKey(key []byte) {
	c.t.Helper()
	content, err := os.ReadFile(c.agentFile())
	if err != nil {
		c.t.Fatal(err)
	}
	encoded := `"key":"` + base64.StdEncoding.EncodeToString(key) + `"`
	replaced := regexp.MustCompile(`"key":"[^"]*"`).ReplaceAllLiteral(content, []byte(encoded))
	if err := os.WriteFile(c.agentFile(), replaced, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func TestAgentWithAKeyThatItCannotUseSaysWhatToDo(t *testing.T) {
	t.Parallel()
	ofOlderVersion, err := x509.MarshalECPrivateKey(newECDSAKey(t))
	if err != nil {
		t.Fatal(err)
	}
	_, admin := startServerAndSignIn(t)
	for name, key := range map[string][]byte{"damaged": []byte("damaged"), "of-an-older-version": ofOlderVersion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t, "5.4.2")
			m.join(admin.in(t), name).stop()
			m.replaceAgentKey(key)

			r := m.nori("", "agent")
			if r.exitCode != exitFailure {
				t.Errorf("the agent exited with %d, want %d", r.exitCode, exitFailure)
			}
			if want := "Delete " + m.agentFile() + " and join"; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
		})
	}
}

func TestAgentDoesNotBlameTheServerForItsOwnFailures(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	for name, prepare := range map[string]func(t *testing.T, m *computer) *exec.Cmd{
		"when its key is damaged": func(t *testing.T, m *computer) *exec.Cmd {
			t.Helper()
			m.in(t).replaceAgentKey([]byte("damaged"))
			return m.command(t.Context(), "agent")
		},
		"when nobody can read what it prints": func(t *testing.T, m *computer) *exec.Cmd {
			t.Helper()
			full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { full.Close() })
			cmd := m.command(t.Context(), "agent")
			cmd.Stdout = full
			return cmd
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t, "5.4.2")
			m.join(admin.in(t), strings.ReplaceAll(name, " ", "-")).stop()

			cmd := prepare(t, m)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil {
				t.Error("the agent exited with 0")
			}
			if strings.Contains(stderr.String(), s.address) {
				t.Errorf("printed %q, which blames the server", stderr.String())
			}
		})
	}
}

func TestServerRefusesAnAgentThatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	s.stop()
	backup := filepath.Join(t.TempDir(), "backup")
	if err := os.CopyFS(backup, os.DirFS(data)); err != nil {
		t.Fatal(err)
	}
	joined := admin.startServer("--data", data, "--listen", s.address)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	joined.stop()
	admin.startServer("--data", backup, "--listen", s.address)
	start := len(admin.auditLog())

	r := m.nori("", "agent")
	checkRefusedMachine(t, r.exitCode, r.stderr)
	if r.stdout != "" {
		t.Errorf("the agent said that it is connected: %s", r.stdout)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Result: "denied"}})
}

// connectAsAgent connects to a server as an agent with this certificate does, or
// as one without any if it is empty. It returns once the server calls the agent or hangs up,
// and whether it called.
func connectAsAgent(t *testing.T, s *server, certificate tls.Certificate) (called bool) {
	t.Helper()
	conn, err := tls.Dial("tcp", s.address, &tls.Config{
		InsecureSkipVerify: true, NextProtos: []string{"nori-agent"},
		// Go would not send a certificate that the server did not issue.
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &certificate, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The server refuses a certificate after the handshake of its client.
	_, err = conn.Read(make([]byte, 1))
	return err == nil
}

func TestAnAgentNeedsACertificateOfTheServer(t *testing.T) {
	t.Parallel()
	forged := forgedCertificate(t, newMLDSAKey(t))
	for name, certificate := range map[string]func(ofMachine tls.Certificate) tls.Certificate{
		"and has none":           func(tls.Certificate) tls.Certificate { return tls.Certificate{} },
		"and has one of its own": func(tls.Certificate) tls.Certificate { return forged },
		"and has the one of a machine without its key": func(ofMachine tls.Certificate) tls.Certificate {
			return tls.Certificate{Certificate: ofMachine.Certificate, PrivateKey: forged.PrivateKey}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			ofMachine := admin.joinByHand(s, "web")
			start := len(admin.auditLog())

			if connectAsAgent(t, s, certificate(ofMachine)) {
				t.Error("the server called an agent that it cannot identify")
			}
			waitUntil(t, "the audit log has the attempt", func() bool { return len(admin.auditLog()) > start })
			checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Result: "denied"}})
		})
	}
}

func TestAuditLogDoesNotBlameAnAgentThatTheServerDidNotRefuse(t *testing.T) {
	t.Parallel()
	for name, giveUp := range map[string]func(net.Conn){
		"because it refuses the server": func(net.Conn) {},
		"because it hangs up":           func(conn net.Conn) { conn.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			start := len(admin.auditLog())
			conn, err := net.Dial("tcp", s.address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			err = tls.Client(conn, &tls.Config{
				InsecureSkipVerify: true, NextProtos: []string{"nori-agent"},
				VerifyConnection: func(tls.ConnectionState) error {
					giveUp(conn)
					return errors.New("this is another server")
				},
			}).Handshake()
			if err == nil {
				t.Fatal("the agent accepted the server")
			}
			waitUntil(t, "the server notices", func() bool {
				return strings.Contains(s.stderr.String(), "handshake error from "+conn.LocalAddr().String())
			})

			// The one that is refused after it shows that the server recorded nothing
			// before.
			connectAsAgent(t, s, tls.Certificate{})
			waitUntil(t, "the audit log has the other attempt", func() bool { return len(admin.auditLog()) > start })
			checkEntries(t, admin.auditLog()[start:], []entry{{Action: "connect-machine", Result: "denied"}})
		})
	}
}
