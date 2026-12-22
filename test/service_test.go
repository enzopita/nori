package test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// installServer installs the server of this computer as a service, and returns
// the access token that it shows.
func (c *computer) installServer(args ...string) string {
	c.t.Helper()
	r := c.nori("", append([]string{"server", "install"}, args...)...)
	if r.exitCode != 0 {
		c.t.Fatalf("server install exited with %d: %s", r.exitCode, r.stderr)
	}
	return tokenPattern.FindString(r.stdout)
}

// checkAnswers checks that the server at an address accepts an access token.
func (c *computer) checkAnswers(address, token string) {
	c.t.Helper()
	if r := c.nori(token, "login", address); r.exitCode != 0 {
		c.t.Errorf("login at %s exited with %d: %s", address, r.exitCode, r.stderr)
	}
}

// checkStopped checks that no server is at an address.
func (c *computer) checkStopped(address, token string) {
	c.t.Helper()
	if r := c.nori(token, "login", address); !strings.Contains(r.stderr, "connection refused") {
		c.t.Errorf("login at %s exited with %d and printed %q, want it to find no server", address, r.exitCode, r.stderr)
	}
}

func TestInstalledServerAnswers(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address)

	c.checkAnswers(address, token)
}

func TestLogOfAnInstalledServerHasNoAccessToken(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	c.installServer("--listen", address)

	log := c.journal(t)
	if !strings.Contains(log, "Listening on "+address) {
		t.Errorf("the log does not say where the server listens:\n%s", log)
	}
	if tokenPattern.MatchString(log) {
		t.Errorf("the log has an access token:\n%s", log)
	}
}

// startServerInJournal starts a server that writes to the journal, as systemd
// does, and returns what it wrote and its exit code. Someone can write a service
// of their own, or delete the data of the installed one.
func (c *computer) startServerInJournal() (log string, exitCode int) {
	c.t.Helper()
	journal, err := os.Create(filepath.Join(c.home, "journal"))
	if err != nil {
		c.t.Fatal(err)
	}
	defer journal.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(journal.Fd()), &stat); err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), patience)
	defer cancel()
	cmd := c.command(ctx, "server", "--listen", "127.0.0.1:0")
	cmd.Stdout, cmd.Stderr = journal, journal
	cmd.Env = append(cmd.Env, fmt.Sprintf("JOURNAL_STREAM=%d:%d", stat.Dev, stat.Ino))

	cmd.Run() //nolint:errcheck // the exit code says it
	content, err := os.ReadFile(journal.Name())
	if err != nil {
		c.t.Fatal(err)
	}
	return string(content), cmd.ProcessState.ExitCode()
}

func TestServerDoesNotShowItsAccessTokenToTheJournal(t *testing.T) {
	t.Parallel()
	log, exitCode := newComputer(t).startServerInJournal()
	if exitCode != exitUnauthenticated {
		t.Errorf("the server exited with %d, want %d", exitCode, exitUnauthenticated)
	}
	if !strings.Contains(log, "nori server install") {
		t.Errorf("printed %q, want it to say what to do", log)
	}
	if tokenPattern.MatchString(log) {
		t.Errorf("the journal has the access token:\n%s", log)
	}
}

func TestServerShowsLaterTheAccessTokenThatItDidNotShowToTheJournal(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	c.startServerInJournal()
	s := c.startServer()
	c.checkAnswers(s.address, s.token())
}

func TestUninstalledServerStops(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address)

	if r := c.nori("", "server", "uninstall"); r.exitCode != 0 {
		t.Errorf("server uninstall exited with %d: %s", r.exitCode, r.stderr)
	}
	c.checkStopped(address, token)
}

func TestUninstallingTheServerKeepsItsData(t *testing.T) {
	t.Parallel()
	for name, chosen := range map[string]string{
		"where it is by default":     "",
		"where the person chose":     "my data",
		"where systemd needs quotes": `50% "$HOME" \data`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			address := freeAddress(t)
			args, data := []string{"--listen", address}, filepath.Join(c.home, ".local", "share", "nori")
			if chosen != "" {
				data = filepath.Join(c.home, chosen)
				args = append(args, "--data", data)
			}
			token := c.installServer(args...)

			r := c.nori("", "server", "uninstall")
			if !strings.Contains(r.stdout, data) {
				t.Errorf("printed %q, want it to say that the data is in %s", r.stdout, data)
			}
			if shown := c.installServer(args...); shown != "" {
				t.Error("installing the server again created an access token, as if there was no data")
			}
			c.in(t).checkAnswers(address, token)
		})
	}
}

func TestUninstallSaysWhenThereIsNoService(t *testing.T) {
	t.Parallel()
	for _, program := range []string{"server", "agent"} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", program, "uninstall")
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, "is not installed") {
				t.Errorf("printed %q, want it to say that the service is not installed", r.stderr)
			}
		})
	}
}

func TestInstallingTheServerAgainKeepsWhatWasChosen(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address, "--data", filepath.Join(c.home, "chosen"))

	if shown := c.installServer(); shown != "" {
		t.Error("the server uses other data")
	}
	c.checkAnswers(address, token)
}

func TestInstallingTheServerAgainChangesItsAddress(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	before, after := freeAddress(t), freeAddress(t)
	token := c.installServer("--listen", before)
	c.installServer("--listen", after)

	c.checkAnswers(after, token)
	c.checkStopped(before, token)
}

func TestServerThatCannotStartIsNotInstalled(t *testing.T) {
	t.Parallel()
	taken := newComputer(t).startServer("--listen", ownAddress()).address
	c := newComputer(t)

	r := c.nori("", "server", "install", "--listen", taken)
	if r.exitCode != exitFailure {
		t.Errorf("server install exited with %d, want %d", r.exitCode, exitFailure)
	}
	if !strings.Contains(r.stderr, "address already in use") {
		t.Errorf("printed %q, want it to say why", r.stderr)
	}
	if r := c.nori("", "server", "uninstall"); !strings.Contains(r.stderr, "is not installed") {
		t.Errorf("server uninstall printed %q, want it to say that there is no service", r.stderr)
	}
}

func TestInstalledServerGoesOnWhenItCannotChange(t *testing.T) {
	t.Parallel()
	taken := newComputer(t).startServer("--listen", ownAddress()).address
	c := newComputer(t)
	address := freeAddress(t)
	token := c.installServer("--listen", address)

	c.nori("", "server", "install", "--listen", taken)
	c.checkAnswers(address, token)
}

func TestServiceNeedsTheSystemdOfTheUser(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	c.write(c.systemd().state("stopped"), "", 0o600)

	r := c.nori("", "server", "install", "--listen", "127.0.0.1:0")
	if r.exitCode != exitFailure {
		t.Errorf("server install exited with %d, want %d", r.exitCode, exitFailure)
	}
	if !strings.Contains(r.stderr, "nori doctor") {
		t.Errorf("printed %q, want it to say how to find the problem", r.stderr)
	}
	if tokenPattern.MatchString(r.stdout) {
		t.Error("the server showed an access token, although it was not installed")
	}
}

func TestNoriNeverRunsAsRoot(t *testing.T) {
	t.Parallel()
	needNamespaces(t)
	for _, args := range [][]string{{"server"}, {"server", "install"}, {"agent"}, {"agent", "install"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			nori := newMachine(t, "5.4.2").command(ctx, args...)
			nori.Path, nori.Args = "/usr/bin/unshare", append([]string{"unshare", "--map-root-user"}, nori.Args...)
			output, err := nori.CombinedOutput()
			if err == nil {
				t.Error("exited with 0")
			}
			if !strings.Contains(string(output), "never runs as root") {
				t.Errorf("printed %q, want it to refuse root", output)
			}
		})
	}
}

// installAgent joins this computer to a server with an agent that runs as a
// service, as the person signed in on admin asks it to.
func (c *computer) installAgent(admin *computer, name string) {
	c.t.Helper()
	command := append([]string{"agent", "install"}, admin.addMachine().flags(c.t)...)
	if r := c.nori("", append(command, "--name", name)...); r.exitCode != 0 {
		c.t.Fatalf("agent install exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestInstalledAgentIsOnline(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").installAgent(admin, "web")
	admin.waitForMachine("web", true)
}

func TestCommandThatAddsAMachineInstallsItsAgent(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	command, found := strings.CutPrefix(admin.addMachine().Command, "nori ")
	if !found {
		t.Fatalf("%q does not run nori", command)
	}
	m := newMachine(t, "5.4.2")
	if r := m.nori("", strings.Fields(command)...); r.exitCode != 0 {
		t.Errorf("the command exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := m.nori("", "agent", "uninstall"); r.exitCode != 0 {
		t.Errorf("the command installed no service: %s", r.stderr)
	}
}

func TestInstalledAgentKeepsNoJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")
	admin.waitForMachine("web", true)

	for path := range modes(t, m.home) {
		content, err := os.ReadFile(path)
		if err != nil {
			continue // a directory
		}
		if tokenPattern.Match(content) {
			t.Errorf("%s has the join token:\n%s", path, content)
		}
	}
}

func TestUninstalledAgentGoesOffline(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")
	admin.waitForMachine("web", true)

	r := m.nori("", "agent", "uninstall")
	if r.exitCode != 0 {
		t.Errorf("agent uninstall exited with %d: %s", r.exitCode, r.stderr)
	}
	if data := filepath.Join(m.home, ".local", "share", "nori-agent"); !strings.Contains(r.stdout, data) {
		t.Errorf("printed %q, want it to say that the data is in %s", r.stdout, data)
	}
	admin.waitForMachine("web", false)
}

func TestUninstalledAgentComesBackWithoutAJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")
	m.nori("", "agent", "uninstall")
	admin.waitForMachine("web", false)

	if r := m.nori("", "agent", "install"); r.exitCode != 0 {
		t.Errorf("agent install exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.waitForMachine("web", true)
}

func TestRemovedMachineJoinsAgainWithTheSameKindOfCommand(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")
	admin.waitForMachine("web", true)
	admin.removeMachine("web")

	m.installAgent(admin, "again")
	admin.waitForMachine("again", true)
}

func TestAgentOfARemovedMachineCanBeUninstalled(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")
	admin.waitForMachine("web", true)
	admin.removeMachine("web")
	waitUntil(t, "the service gives up", func() bool { return m.systemd().activeState("nori-agent") == "failed" })

	if r := m.nori("", "agent", "uninstall"); r.exitCode != 0 {
		t.Errorf("agent uninstall exited with %d: %s", r.exitCode, r.stderr)
	}
	if state := m.systemd().activeState("nori-agent"); state != "inactive" {
		t.Errorf("systemd still says that the service is %s", state)
	}
}

func TestAgentOfARemovedMachineIsNotInstalled(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	admin.removeMachine("web")

	r := m.nori("", "agent", "install")
	checkRefusedMachine(t, r.exitCode, r.stderr)
	if r := m.nori("", "agent", "uninstall"); !strings.Contains(r.stderr, "is not installed") {
		t.Errorf("agent uninstall printed %q, want it to say that there is no service", r.stderr)
	}
}

func TestAgentIsInstalledWhileItsServerIsOff(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	s.stop()

	if r := m.nori("", "agent", "install"); r.exitCode != 0 {
		t.Errorf("agent install exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.startServer("--data", data, "--listen", s.address)
	admin.waitForMachine("web", true)
}

func TestAgentThatCannotJoinIsNotInstalled(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	used := admin.addMachine().flags(t)
	newMachine(t, "5.4.2").startAgent(append([]string{"agent"}, used...)...)

	for name, args := range map[string][]string{
		"without a server":       {"agent", "install"},
		"with a used join token": append([]string{"agent", "install", "--name", "other"}, used...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t, "5.4.2")
			if r := m.nori("", args...); r.exitCode != exitUnauthenticated {
				t.Errorf("agent install exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
			}
			if r := m.nori("", "agent", "uninstall"); !strings.Contains(r.stderr, "is not installed") {
				t.Errorf("agent uninstall printed %q, want it to say that there is no service", r.stderr)
			}
		})
	}
}

func TestAgentThatCannotBeInstalledKeepsTheJoinToken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	flags := admin.addMachine().flags(t)
	m := newMachine(t, "5.4.2")
	m.write(m.systemd().state("stopped"), "", 0o600)

	if r := m.nori("", append([]string{"agent", "install"}, flags...)...); r.exitCode != exitFailure {
		t.Errorf("agent install exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
	}
	m.startAgent(append([]string{"agent"}, flags...)...)
}

func TestInstalledAgentGoesOnWhenItCannotJoinAgain(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.installAgent(admin, "web")

	r := m.nori("", append([]string{"agent", "install"}, admin.addMachine().flags(t)...)...)
	if !strings.Contains(r.stderr, "already joined") {
		t.Errorf("printed %q, want it to say that the machine already joined", r.stderr)
	}
	admin.waitForMachine("web", true)
}

func TestInstallingTheServerAnswersInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	address := freeAddress(t)
	server := parseJSON(t, c.nori("", "server", "install", "--listen", address, "--json").stdout)
	if server["address"] != address {
		t.Errorf("server install says that the address is %q, want %s", server["address"], address)
	}
	c.checkAnswers(address, server["access_token"])
}

func TestInstallingTheAgentAnswersInJSON(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	flags := append([]string{"agent", "install", "--name", "web", "--json"}, admin.addMachine().flags(t)...)
	agent := parseJSON(t, newMachine(t, "5.4.2").nori("", flags...).stdout)
	if agent["name"] != "web" {
		t.Errorf("agent install says that the machine is %q, want web", agent["name"])
	}
	if agent["server"] != s.address {
		t.Errorf("agent install says that the server is %q, want %s", agent["server"], s.address)
	}
}

func TestUninstallingAnswersInJSON(t *testing.T) {
	t.Parallel()
	c := newMachine(t, "5.4.2")
	address := freeAddress(t)
	c.checkAnswers(address, c.installServer("--listen", address))
	c.installAgent(c, "web")

	for program, data := range map[string]string{"server": "nori", "agent": "nori-agent"} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			uninstalled := parseJSON(t, c.in(t).nori("", program, "uninstall", "--json").stdout)
			if want := filepath.Join(c.home, ".local", "share", data); uninstalled["data"] != want {
				t.Errorf("says that the data is in %q, want %s", uninstalled["data"], want)
			}
		})
	}
}

func TestInstallWarnsWhenTheServiceNeedsALogin(t *testing.T) {
	t.Parallel()
	const fix = "sudo loginctl enable-linger nori"
	for name, lingers := range map[string]bool{"without lingering": false, "with lingering": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.programs["systemctl"] = "inactive"
			if !lingers {
				delete(s.files, "/var/lib/systemd/linger/nori")
			}
			r := newComputer(t).noriOn(s, "server", "install", "--listen", "0.0.0.0:6674")
			if r.exitCode != 0 {
				t.Errorf("server install exited with %d: %s", r.exitCode, r.stderr)
			}
			if warned := strings.Contains(r.stderr, fix); warned == lingers {
				t.Errorf("printed %q, want it to say %q: %v", r.stderr, fix, !lingers)
			}
		})
	}
}
