package test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// chmod changes the mode of a file or directory, whatever the umask is.
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// openDirectory returns a new directory that every user can enter.
func openDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	chmod(t, filepath.Dir(dir), 0o755)
	chmod(t, dir, 0o755)
	return dir
}

var fixPattern = regexp.MustCompile(`To change that: (chmod .+) \(`)

// runFix runs the command that a warning gives to change what it is about.
func runFix(t *testing.T, warning string) {
	t.Helper()
	fix := fixPattern.FindStringSubmatch(warning)
	if fix == nil {
		t.Fatalf("%q does not say how to change it", warning)
	}
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", fix[1]).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", fix[1], err, out)
	}
}

// runFix waits for the process to warn, and runs the command that the warning gives.
// The warning can arrive after what the process printed for its start.
func (p *process) runFix() {
	p.t.Helper()
	waitUntil(p.t, "nori says how to change what it warns about", func() bool { return fixPattern.MatchString(p.stderr.String()) })
	runFix(p.t, p.stderr.String())
}

// exposeServer returns the data of a server that ran before, in a directory that
// every user can enter, where they can read the file with this name.
func (c *computer) exposeServer(name string) (data string) {
	c.t.Helper()
	data = filepath.Join(openDirectory(c.t), "it's data") // a shell would change this name
	if err := os.Mkdir(data, 0o700); err != nil {
		c.t.Fatal(err)
	}
	c.startServer("--data", data).stop()
	chmod(c.t, data, 0o755)
	chmod(c.t, filepath.Join(data, name), 0o644)
	return data
}

const serverWarning = "other users can read the data of the server"

func TestServerWarnsWhenOthersCanReadItsData(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"nori.db", "nori.key"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			s := c.startServer("--data", c.exposeServer(name))
			s.waitForMessage("Warning: " + serverWarning)
		})
	}
}

func TestCommandOfTheWarningProtectsAllTheDataOfTheServer(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := c.exposeServer("nori.db")

	// While the server runs, some of its data is in other files.
	c.startServer("--data", data).runFix()
	for path, mode := range modes(t, data) {
		if !mode.IsDir() && mode.Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", path, mode)
		}
	}
}

func TestServerDoesNotWarnAboutDataThatItsDirectoryProtects(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := c.exposeServer("nori.key")
	chmod(t, data, 0o700)

	s := c.startServer("--data", data)
	s.stop() // so that it printed everything
	if text := s.stderr.String(); text != "" {
		t.Errorf("printed %q", text)
	}
}

func TestServerWarnsInJSONWhenOthersCanReadItsData(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--data", c.exposeServer("nori.key"), "--json")
	if warning := parseJSON(t, s.stdout.String())["warning"]; !strings.Contains(warning, serverWarning) {
		t.Errorf("the warning is %q, want it to say %q", warning, serverWarning)
	}
	if text := s.stderr.String(); text != "" {
		t.Errorf("printed %q besides the JSON", text)
	}
}

// exposeAgent joins this computer to the server where admin signed in, stops the
// agent, and returns its data, which every user can read.
func (c *computer) exposeAgent(admin *computer) (data string) {
	c.t.Helper()
	data = filepath.Join(openDirectory(c.t), "agent")
	c.startAgent(append(admin.addMachine().arguments(c.t), "--data", data)...).stop()
	chmod(c.t, data, 0o755)
	chmod(c.t, filepath.Join(data, "agent.json"), 0o644)
	return data
}

const agentWarning = "other users can read the data of the agent"

func TestAgentWarnsOnlyOnceWhenOthersCanReadItsData(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	agent := m.startAgent("agent", "--data", m.exposeAgent(admin))

	s.stop()
	admin.startServer("--data", data, "--listen", s.address)
	waitUntil(t, "the agent is connected again", func() bool { return strings.Count(agent.stdout.String(), "is connected to") == 2 })
	agent.stop() // so that it printed everything
	if n := strings.Count(agent.stderr.String(), "Warning: "+agentWarning); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, agent.stderr.String())
	}
}

func TestCommandOfTheWarningProtectsTheDataOfTheAgent(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	data := m.exposeAgent(admin)

	agent := m.startAgent("agent", "--data", data)
	agent.runFix()
	agent.stop()
	again := m.startAgent("agent", "--data", data)
	again.stop() // so that it printed everything
	if text := again.stderr.String(); text != "" {
		t.Errorf("printed %q", text)
	}
}

func TestAgentWarnsInJSONWhenOthersCanReadItsData(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	agent := m.startAgent("agent", "--data", m.exposeAgent(admin), "--json")
	if warning := parseJSON(t, agent.stdout.String())["warning"]; !strings.Contains(warning, agentWarning) {
		t.Errorf("the warning is %q, want it to say %q", warning, agentWarning)
	}
	if text := agent.stderr.String(); text != "" {
		t.Errorf("printed %q besides the JSON", text)
	}
}

// startServerAndExposeSession returns a computer where a person signed in to a
// server, and where every user can read the session.
func startServerAndExposeSession(t *testing.T) *computer {
	t.Helper()
	_, c := startServerAndSignIn(t)
	session := filepath.Join(c.home, ".config", "nori", "session.json")
	for _, dir := range []string{filepath.Dir(c.home), c.home, filepath.Join(c.home, ".config"), filepath.Dir(session)} {
		chmod(t, dir, 0o755)
	}
	chmod(t, session, 0o644)
	return c
}

const sessionWarning = "other users can read your session"

func TestCommandsWarnWhenOthersCanReadTheSession(t *testing.T) {
	t.Parallel()
	c := startServerAndExposeSession(t)
	for _, args := range [][]string{{"whoami"}, {"token", "list"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			r := c.in(t).nori("", args...)
			if r.exitCode != 0 {
				t.Errorf("exited with %d", r.exitCode)
			}
			checkLines(t, r.stderr, "^Warning: "+sessionWarning)
		})
	}
}

func TestCommandOfTheWarningProtectsTheSession(t *testing.T) {
	t.Parallel()
	c := startServerAndExposeSession(t)
	runFix(t, c.nori("", "whoami").stderr)
	if r := c.nori("", "whoami"); r.stderr != "" {
		t.Errorf("printed %q", r.stderr)
	}
}

func TestSessionThatOthersCanReadAddsNothingToTheJSON(t *testing.T) {
	t.Parallel()
	r := startServerAndExposeSession(t).nori("", "token", "list", "--json")
	parseJSON(t, r.stdout)
	if r.stderr != "" {
		t.Errorf("printed %q besides the JSON", r.stderr)
	}
}

func TestWhoAmIWarnsInJSONWhenOthersCanReadTheSession(t *testing.T) {
	t.Parallel()
	r := startServerAndExposeSession(t).nori("", "whoami", "--json")
	if warning := parseJSON(t, r.stdout)["warning"]; !strings.Contains(warning, sessionWarning) {
		t.Errorf("the warning is %q, want it to say %q", warning, sessionWarning)
	}
	if r.stderr != "" {
		t.Errorf("printed %q besides the JSON", r.stderr)
	}
}
