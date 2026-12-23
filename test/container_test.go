package test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

// podmanContainer is what Podman says of a container.
type podmanContainer struct {
	name, image, state string
	age                time.Duration
}

// hasContainers makes the stand-in for Podman list these containers, the way
// that the real one does.
func (c *computer) hasContainers(containers ...podmanContainer) {
	c.t.Helper()
	list := []map[string]any{}
	for _, container := range containers {
		list = append(list, map[string]any{
			"Names":   []string{container.name},
			"Image":   container.image,
			"State":   container.state,
			"Created": time.Now().Add(-container.age).Unix(),
		})
	}
	answer, err := json.Marshal(list)
	if err != nil {
		c.t.Fatal(err)
	}
	c.podmanLists(answer)
}

// podmanLists is what the stand-in for Podman answers when it is asked for the
// containers.
func (c *computer) podmanLists(answer []byte) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "containers.json"), answer, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// podmanAnswersWith replaces what the stand-in for Podman does when it is asked
// for the containers with a script.
func (c *computer) podmanAnswersWith(script string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "containers.sh"), []byte(script), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// breaksPodmanFor makes the stand-in for Podman run a script instead of the commands that
// match these patterns of sh, until the test calls undo.
func (c *computer) breaksPodmanFor(commands, script string) (undo func()) {
	c.t.Helper()
	c.keepsFile("podman.sh", "case \"$*\" in\n"+commands+")\n"+script+"\n;;\nesac\n")
	return func() {
		c.t.Helper()
		if err := os.Remove(filepath.Join(c.home, "podman.sh")); err != nil {
			c.t.Fatal(err)
		}
	}
}

// damagesPodman damages the database of Podman while its containers run, as a loss of
// power can: Podman cannot read the containers, and still lists everything else.
func (c *computer) damagesPodman() (undo func()) {
	c.t.Helper()
	return c.breaksPodmanFor(`ps\ *|info\ *|container\ inspect\ *|network\ rm\ *|rm\ --force\ *|healthcheck\ run\ *`, failsWith(saysDamaged, 125))
}

// breaksPodman makes every command of Podman fail with a line of error, but the one that
// says its version. That is how a damaged one is too, once the machine started again.
func (c *computer) breaksPodman(said string) {
	c.t.Helper()
	c.breaksPodmanFor("--version) ;;\n*", failsWith(said, 125))
}

// askedOfPodman returns the arguments of each command that the stand-in for
// Podman received.
func (c *computer) askedOfPodman() []string {
	c.t.Helper()
	asked, err := os.ReadFile(filepath.Join(c.home, "asked-of-podman"))
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(asked), "\n"), "\n")
}

// forgetsAsked makes askedOfPodman begin again.
func (c *computer) forgetsAsked() {
	c.t.Helper()
	c.keepsFile("asked-of-podman", "")
}

// listings returns the commands that the stand-in for Podman received and that list
// containers.
func (c *computer) listings() []string {
	c.t.Helper()
	return slices.DeleteFunc(c.askedOfPodman(), func(asked string) bool { return !strings.HasPrefix(asked, "ps ") })
}

// container is what "nori container list" says about one container.
type container struct {
	Machine   string `json:"machine"`
	Name      string `json:"name"`
	Image     string `json:"image"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
	Kind      string `json:"kind"`
	Project   string `json:"project"`
	App       string `json:"app"`
	AppID     string `json:"app_id"`
}

// containerList is what "nori container list" answers to a tool.
type containerList struct {
	Containers      []container `json:"containers"`
	MissingMachines []string    `json:"missing_machines"`
}

func (c *computer) containers() containerList {
	c.t.Helper()
	r := c.nori("", "container", "list", "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("container list exited with %d: %s", r.exitCode, r.stderr)
	}
	var list containerList
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil {
		c.t.Fatalf("container list printed %q: %v", r.stdout, err)
	}
	return list
}

func TestContainerListShowsTheContainersOfAMachine(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(
		podmanContainer{"site", "docker.io/library/nginx:latest", "running", 3 * 24 * time.Hour},
		podmanContainer{"backup", "docker.io/library/alpine:3.22", "exited", 5 * time.Hour},
	)
	web.join(admin, "web")

	r := admin.nori("", "container", "list")
	checkLines(t, r.stdout,
		`^MACHINE +NAME +IMAGE +STATE +AGE +KIND$`,
		`^web +backup +docker\.io/library/alpine:3\.22 +exited +5h +unmanaged$`,
		`^web +site +docker\.io/library/nginx:latest +running +3d +unmanaged$`,
	)
	if r.stderr != "" {
		t.Errorf("printed %q to standard error", r.stderr)
	}
}

// The answers in testdata are those of real machines, of which these versions
// run on Debian 13 and on Ubuntu 26.04.
func TestContainerListReadsWhatEachPodmanAnswers(t *testing.T) {
	t.Parallel()
	const (
		alpine = "docker.io/library/alpine:latest"
		digest = "docker.io/library/alpine@sha256:4982316723c1242097cdb63f1362899011d8f95168da8a619a774453b7d9e1c1"
	)
	for version, want := range map[string][]container{
		"5.4.2": {
			{Machine: "web", Name: "db", Image: alpine, State: "exited", CreatedAt: "2026-12-22T00:34:08Z", Kind: "unmanaged"},
			{Machine: "web", Name: "e2fca5031295-infra", Image: "localhost/podman-pause:5.4.2-1766335321", State: "running", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
			{Machine: "web", Name: "from-directory", Image: "", State: "running", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
			{Machine: "web", Name: "never-started", Image: digest, State: "created", CreatedAt: "2026-12-22T00:34:08Z", Kind: "unmanaged"},
			{Machine: "web", Name: "web", Image: alpine, State: "running", CreatedAt: "2026-12-22T00:34:08Z", Kind: "unmanaged"},
		},
		"5.7.0": {
			{Machine: "web", Name: "c2edc847eded-infra", Image: "", State: "running", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
			{Machine: "web", Name: "db", Image: alpine, State: "exited", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
			{Machine: "web", Name: "from-directory", Image: "", State: "running", CreatedAt: "2026-12-22T00:34:10Z", Kind: "unmanaged"},
			{Machine: "web", Name: "never-started", Image: digest, State: "created", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
			{Machine: "web", Name: "web", Image: alpine, State: "running", CreatedAt: "2026-12-22T00:34:09Z", Kind: "unmanaged"},
		},
	} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			answer, err := os.ReadFile(filepath.Join("testdata", "podman-"+version+"-ps.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, version)
			web.podmanLists(answer)
			web.join(admin, "web")

			if got := admin.containers().Containers; !slices.Equal(got, want) {
				t.Errorf("container list has:\n%+v\nwant:\n%+v", got, want)
			}
		})
	}
}

func TestContainerListShowsThatAContainerHasNoImage(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(podmanContainer{"from-directory", "", "running", 2 * time.Hour})
	web.join(admin, "web")

	checkLines(t, admin.nori("", "container", "list").stdout,
		`^MACHINE `,
		`^web +from-directory +- +running +2h +unmanaged$`,
	)
}

func TestContainerListSaysHowOldAContainerIs(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		age  time.Duration
		want string
	}{
		"in seconds":                             {40 * time.Second, `4\ds`},
		"in minutes":                             {30*time.Minute + 20*time.Second, "30m"},
		"in hours":                               {23*time.Hour + 30*time.Minute, "23h"},
		"in days":                                {400*24*time.Hour + time.Hour, "400d"},
		"when the clock of its machine is ahead": {-time.Hour, "0s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			web.hasContainers(podmanContainer{"site", "nginx", "running", test.age})
			web.join(admin, "web")

			checkLines(t, admin.nori("", "container", "list").stdout,
				`^MACHINE `,
				`^web +site +nginx +running +`+test.want+` +unmanaged$`,
			)
		})
	}
}

func TestContainerListCoversEveryMachine(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"web", "db"} {
		m := newMachine(t, "5.4.2")
		m.hasContainers(podmanContainer{name + "-2", "nginx", "running", 0}, podmanContainer{name + "-1", "nginx", "exited", 0})
		m.join(admin, name)
	}

	var got []string
	for _, c := range admin.containers().Containers {
		got = append(got, c.Machine+"/"+c.Name)
	}
	if want := []string{"db/db-1", "db/db-2", "web/web-1", "web/web-2"}; !slices.Equal(got, want) {
		t.Errorf("container list has %v, want %v", got, want)
	}
}

func TestContainerListCanBeFilteredByMachine(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"web", "db"} {
		m := newMachine(t, "5.4.2")
		m.hasContainers(podmanContainer{"in-" + name, "nginx", "running", 2 * time.Hour})
		m.join(admin, name)
	}

	checkLines(t, admin.nori("", "container", "list", "--machine", "db").stdout,
		`^MACHINE `,
		`^db +in-db +nginx +running +2h +unmanaged$`,
	)
}

func TestContainerListRefusesAMachineThatDoesNotExist(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")

	for name, test := range map[string]struct{ machine, message string }{
		"because no machine has the name": {"db", "no machine has this name"},
		"because the name is empty":       {"", "cannot be the name of a machine"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "container", "list", "--machine", test.machine)
			if r.exitCode != exitFailure {
				t.Errorf("container list exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, test.message) {
				t.Errorf("printed %q, want it to say %q", r.stderr, test.message)
			}
		})
	}
}

func TestContainerListNamesTheMachinesThatDoNotAnswer(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(m *computer, agent *process){
		"because the agent stopped":                 func(_ *computer, agent *process) { agent.stop() },
		"because the agent hangs":                   func(_ *computer, agent *process) { agent.signal(syscall.SIGSTOP) },
		"because its Podman fails":                  func(m *computer, _ *process) { m.podmanAnswersWith("echo broken >&2; exit 125") },
		"because its Podman hangs":                  func(m *computer, _ *process) { m.podmanAnswersWith("sleep 60") },
		"because its Podman answers something else": func(m *computer, _ *process) { m.podmanLists([]byte("CONTAINER ID")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web, db := newMachine(t, "5.4.2"), newMachine(t, "5.4.2")
			web.hasContainers(podmanContainer{"site", "nginx", "running", 2 * time.Hour})
			web.join(admin, "web")
			fail(db, db.join(admin, "db"))

			r := admin.nori("", "container", "list")
			if r.exitCode != 0 {
				t.Errorf("container list exited with %d", r.exitCode)
			}
			checkLines(t, r.stdout, `^MACHINE `, `^web +site +nginx +running +2h +unmanaged$`)
			if want := "Warning: the list is missing the containers of db"; !strings.HasPrefix(r.stderr, want) {
				t.Errorf("printed %q, want it to start with %q", r.stderr, want)
			}
		})
	}
}

func TestContainerListNamesTheMissingMachinesInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web").stop()

	r := admin.nori("", "container", "list", "--json")
	if want := `{"containers":[],"missing_machines":["web"]}` + "\n"; r.stdout != want {
		t.Errorf("container list --json printed %q, want %q", r.stdout, want)
	}
	if r.stderr != "" {
		t.Errorf("printed %q besides the JSON", r.stderr)
	}
}

func TestContainerListIsEmptyBeforeAnyMachineJoins(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	r := admin.nori("", "container", "list", "--json")
	if want := `{"containers":[],"missing_machines":[]}` + "\n"; r.stdout != want {
		t.Errorf("container list --json printed %q, want %q: %s", r.stdout, want, r.stderr)
	}
}

// Each machine that hangs takes as long as the server waits for one. Asked one
// after the other, these would take longer than the test waits.
func TestMachinesThatHangDoNotAddUp(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	want := []string{"db", "mail", "web"}
	for _, name := range want {
		newMachine(t, "5.4.2").join(admin, name).signal(syscall.SIGSTOP)
	}

	if got := admin.containers().MissingMachines; !slices.Equal(got, want) {
		t.Errorf("the list is missing the containers of %v, want %v", got, want)
	}
}

func TestMachineThatAnswersAgainIsListed(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(podmanContainer{"site", "nginx", "running", 0})
	agent := web.join(admin, "web")
	// The server ends the connection of an agent that does not answer its first
	// call. After this answer, that call is over.
	if got := len(admin.containers().Containers); got != 1 {
		t.Fatalf("container list has %d containers, want 1", got)
	}
	agent.signal(syscall.SIGSTOP)
	if missing := admin.containers().MissingMachines; len(missing) != 1 {
		t.Fatalf("the list is missing the containers of %v, want those of web", missing)
	}

	agent.signal(syscall.SIGCONT)
	if got := len(admin.containers().Containers); got != 1 {
		t.Errorf("container list has %d containers, want 1", got)
	}
}

// Someone can run the agent by hand on a machine where it runs already.
func TestSecondAgentLeavesTheFirstOne(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(podmanContainer{"site", "nginx", "running", 0})
	web.join(admin, "web")
	second := web.startAgentOffline()
	second.waitForMessage(saysAnotherIsConnected)

	if got := len(admin.containers().Containers); got != 1 {
		t.Errorf("container list has %d containers while the second one runs, want 1", got)
	}
	second.stop()
	if got := len(admin.containers().Containers); got != 1 {
		t.Errorf("container list has %d containers after the second one stopped, want 1", got)
	}
}

func TestAgentStopsAPodmanThatHangs(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	stopped := filepath.Join(web.home, "stopped")
	web.join(admin, "web")
	web.podmanAnswersWith("trap 'touch " + stopped + "; exit' TERM; while :; do sleep 0.1; done")

	admin.containers()
	waitUntil(t, "the agent stops its Podman", func() bool {
		_, err := os.Stat(stopped)
		return err == nil
	})
}

func TestContainerListShowsALongName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	name := strings.Repeat("n", 300) // Podman 5.4 and 5.7 accept it
	web.hasContainers(podmanContainer{name, "nginx", "running", 0})
	web.join(admin, "web")

	list := admin.containers().Containers
	if len(list) != 1 {
		t.Fatalf("container list has %d containers, want 1", len(list))
	}
	if list[0].Name != name {
		t.Errorf("container list has %q, want %q", list[0].Name, name)
	}
}

// Podman limits neither the name of a container nor the path of an archive that it was
// created from, and Nori does not choose what other people create.
func TestStrangeContainerHidesNoOther(t *testing.T) {
	t.Parallel()
	const clearScreen = "\x1b[2J"
	long := strings.Repeat("n", 2000)
	cut := strings.Repeat("n", 999) + "…"
	for name, test := range map[string]struct {
		strange             podmanContainer
		wantName, wantImage string
	}{
		"with a long name":                       {podmanContainer{long, "nginx", "running", 0}, cut, "nginx"},
		"with a name that is not one":            {podmanContainer{clearScreen, "nginx", "running", 0}, "\ufffd[2J", "nginx"},
		"with a long image":                      {podmanContainer{"other", long, "running", 0}, "other", cut},
		"with an image from a path with a space": {podmanContainer{"other", "docker-archive:/srv/my images/ação.tar", "running", 0}, "other", "docker-archive:/srv/my images/ação.tar"},
		"with an image that is not one":          {podmanContainer{"other", clearScreen, "running", 0}, "other", "\ufffd[2J"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			web.hasContainers(test.strange, podmanContainer{"site", "nginx", "running", 0})
			web.join(admin, "web")

			found := map[string]string{}
			for _, c := range admin.containers().Containers {
				found[c.Name] = c.Image
			}
			if want := map[string]string{test.wantName: test.wantImage, "site": "nginx"}; !maps.Equal(found, want) {
				t.Errorf("container list has %q, want %q", found, want)
			}
			if r := admin.nori("", "container", "list"); strings.Contains(r.stdout, "\x1b") {
				t.Errorf("container list shows a control character:\n%q", r.stdout)
			}
		})
	}
}

// Someone else may control a machine, and choose what it answers.
func TestContainerListCannotTakeControlOfTheTerminal(t *testing.T) {
	t.Parallel()
	const site = `{"name":"site","image":"nginx","state":"running","created_at":"2026-01-01T00:00:00Z"}`
	for name, hidden := range map[string]string{
		"with a name":   strings.Replace(site, "site", `\u001b[2J`, 1),
		"with an image": strings.Replace(site, "nginx", `\u001b[2J`, 1),
		"with a state":  strings.Replace(site, "running", `\u001b[2J`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.joinHostileMachine(s, "web", map[string]string{
				hostile.Description: hostile.HonestMachine, hostile.Containers: "[" + hidden + "]",
			})

			r := admin.nori("", "container", "list")
			if strings.Contains(r.stdout, "\x1b") {
				t.Errorf("container list shows a control character:\n%q", r.stdout)
			}
			if !strings.Contains(r.stderr, "missing the containers of web") {
				t.Errorf("printed %q, want it to name the machine", r.stderr)
			}
		})
	}
}

func TestAnyAccessTokenListsTheContainers(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(podmanContainer{"site", "nginx", "running", 0})
	web.join(admin, "web")
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)

	if got := len(assistant.containers().Containers); got != 1 {
		t.Errorf("a read access token sees %d containers, want 1", got)
	}
}

func TestContainerListSaysWhichContainersItCannotSee(t *testing.T) {
	t.Parallel()
	r := newComputer(t).nori("", "container", "list", "--help")
	help := strings.Join(strings.Fields(r.stdout), " ") // wherever its lines end
	for _, part := range []string{"Only the containers of the nori user", "Those of root and of other users are not"} {
		if !strings.Contains(help, part) {
			t.Errorf("the help does not say %q:\n%s", part, r.stdout)
		}
	}
}

func TestAPIOffersOnlyToReadContainers(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	found := 0
	for path, operations := range newTool(t, s).openAPIDocument("Bearer " + s.token()).Paths {
		if !strings.Contains(path, "container") {
			continue
		}
		found++
		if methods := slices.Sorted(maps.Keys(operations)); !slices.Equal(methods, []string{"get"}) {
			t.Errorf("the API offers %v on %s", methods, path)
		}
	}
	if found == 0 {
		t.Error("the API describes no path for containers")
	}
}

func TestAgentAsksPodmanOnlyToRead(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.join(admin, "web")
	admin.containers()

	want := []string{"--version", "info --format {{.Store.VolumePath}}", "ps --all --format json", "volume ls --format json"}
	asked := web.askedOfPodman() // each one more than once
	slices.Sort(asked)
	if got := slices.Compact(asked); !slices.Equal(got, want) {
		t.Errorf("the agent asked Podman for %q, want %q", got, want)
	}
}

// checkLines compares each line of an output with a pattern.
func checkLines(t *testing.T, output string, patterns ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(lines) != len(patterns) {
		t.Fatalf("printed %d lines, want %d:\n%s", len(lines), len(patterns), output)
	}
	for i, pattern := range patterns {
		if !regexp.MustCompile(pattern).MatchString(lines[i]) {
			t.Errorf("line %d is %q, want it to match %s", i+1, lines[i], pattern)
		}
	}
}
