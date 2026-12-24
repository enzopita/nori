package test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// takenRanges is how many ranges of user IDs the tests took, from the last one down.
// Each server gives them out from the first one, and the tests share a machine, so
// their projects would have the same range.
var takenRanges atomic.Int32

// joinWithProjects starts a server with projects that have ranges of their own on
// the machine, which joins it as web.
func (m *podmanMachine) joinWithProjects(names ...string) (s *server, admin *computer, agent *process) {
	m.t.Helper()
	s, admin, first := m.startServerWithRanges(len(names))
	for i, name := range names {
		created := admin.createProject(name)
		if created.IDRange != first+i {
			m.t.Fatalf("the project %s has the range %d, want %d", name, created.IDRange, first+i)
		}
		m.projects = append(m.projects, created.ID)
	}
	return s, admin, m.join(admin)
}

// startServerWithRanges starts a server whose next projects have ranges of their own on
// the machine, and returns the first of them.
func (m *podmanMachine) startServerWithRanges(projects int) (s *server, admin *computer, first int) {
	m.t.Helper()
	first = 256 - int(takenRanges.Add(int32(projects)))
	s, admin = startServerWithProjects(m.t, fmt.Sprintf(`WITH RECURSIVE numbers (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM numbers LIMIT %d)
		INSERT INTO projects (id, name, id_range, removed_at) SELECT 'past-' || n, 'past-' || n, n, 100 FROM numbers`, first))
	return s, admin, first
}

// inspect returns what Podman says of the container of an app, in a format.
func (m *podmanMachine) inspect(created app, format string) string {
	m.t.Helper()
	return strings.TrimSpace(m.run("podman", "container", "inspect", "--format", format, appPrefix+created.ID))
}

// unitOf returns the unit of an app.
func (m *podmanMachine) unitOf(id string) string {
	m.t.Helper()
	content, err := os.ReadFile(m.quadletOf(app{ID: id}))
	if err != nil {
		m.t.Fatal(err)
	}
	return string(content)
}

// container returns what tells the container of an app apart from the ones before it,
// or nothing if the app has none.
func (m *podmanMachine) container(of app) string {
	m.t.Helper()
	return m.run("podman", "ps", "--all", "--no-trunc", "--filter", "name=^"+appPrefix+of.ID+"$", "--format", "{{.ID}} {{.Pid}} {{.StartedAt}}")
}

// fetch returns what an app receives from an address.
func (m *podmanMachine) fetch(from app, address string) (string, error) {
	return m.try("podman", "exec", appPrefix+from.ID, "/"+appProgram, "fetch", address)
}

// createServing creates apps that answer with their full names, all at the same time,
// as several people would.
func (m *podmanMachine) createServing(admin *computer, names ...string) map[string]app {
	m.t.Helper()
	registry := m.startRegistry()
	started := map[string]appOperation{}
	for _, name := range names {
		image := registry.push(strings.ReplaceAll(name, "/", "-"), appImage{command: []string{"serve", name}})
		started[name] = readJSON[appOperation](admin, "app", "create", name, "--image", image, "--no-wait")
	}
	apps := map[string]app{}
	for _, name := range names {
		waitAtMost(m.t, operationPatience, "the app "+name+" is created", func() bool { return admin.operation(started[name].ID).Result != "running" })
		if o := admin.operation(started[name].ID); o.Result != "succeeded" {
			m.t.Fatalf("the app %s was not created: %s", name, o.Reason)
		}
		apps[name] = readJSON[app](admin, "app", "show", name)
	}
	return apps
}

// addressOf returns where an app answers, without its name.
func (m *podmanMachine) addressOf(created app) string {
	m.t.Helper()
	return "http://" + m.inspect(created, "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}") + ":8080"
}

func TestPodmanAppIsReadyAfterItRanForTenSeconds(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}, inIndex: true})

	start := time.Now()
	if r := admin.createApp("blog/web", "--image", image); r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	if took := time.Since(start); took < 10*time.Second {
		t.Errorf("the app was ready after %s", took)
	}
	created := readJSON[app](admin, "app", "show", "blog/web")
	if want := "running"; created.State != want {
		t.Errorf("the app is %s, want %s", created.State, want)
	}
	digest, found := strings.CutPrefix(created.Image, "docker.io/"+m.name+"/app@")
	if !found {
		t.Fatalf("the app has the image %s, want a version of the one that it asked for", created.Image)
	}
	if !registry.published(digest) {
		t.Errorf("the app has the image %s, want a version that the registry has", created.Image)
	}
	if got := m.inspect(created, "{{.ImageName}}"); got != created.Image {
		t.Errorf("the container runs %s, want %s", got, created.Image)
	}
	if !strings.Contains(m.unitOf(created.ID), "[Install]\n") {
		t.Error("the app does not start with the machine")
	}
	listed := admin.containerNamed(appPrefix + created.ID)
	if want := "app"; listed.Kind != want {
		t.Errorf("the list of containers has the kind %q, want %q", listed.Kind, want)
	}
	if listed.Project != "blog" {
		t.Errorf("the list of containers has the project %q, want blog", listed.Project)
	}
	if listed.App != "web" {
		t.Errorf("the list of containers has the app %q, want web", listed.App)
	}
	if listed.AppID != created.ID {
		t.Errorf("the list of containers has the ID of the app %s, want %s", listed.AppID, created.ID)
	}
}

// idOnMachine returns which ID of the machine an ID of Podman is, according to a map
// of the kernel. The system can give a user several ranges.
func idOnMachine(t *testing.T, ids string, id int) int {
	t.Helper()
	for line := range strings.Lines(ids) {
		var inside, outside, amount int
		if _, err := fmt.Sscan(line, &inside, &outside, &amount); err != nil {
			t.Fatal(err)
		}
		if id >= inside && id < inside+amount {
			return outside + id - inside
		}
	}
	t.Fatalf("Podman does not have the ID %d:\n%s", id, ids)
	return 0
}

func TestPodmanDownloadThatIsCancelledLeavesNothing(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	release := registry.hold()
	defer release()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", image, "--no-wait")
	registry.waitForDownload()

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if left := m.traces(m.projects[0]); left != "" {
		t.Errorf("the machine still has\n%s", left)
	}
	if left := m.images(); len(left) != 0 {
		t.Errorf("the machine downloaded %v", left)
	}
	release()
	if created := admin.createdApp("blog/web", "--image", image); created.State != "running" {
		t.Errorf("the next app with the name is %s, want running", created.State)
	}
}

// Podman takes the network from all the containers of a user when the first one that
// started ends, unless something holds it. This test is not parallel, so that its app is
// the first one on a machine without other containers.
func TestPodmanAppThatEndsLeavesTheNetworkOfTheOthers(t *testing.T) { //nolint:paralleltest // the comment says why
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	first := admin.createdApp("blog/first", "--image", image)
	web := admin.createdApp("blog/web", "--image", image)

	for range 2 { // the first container that Podman started, and then one that it started again
		before := m.container(first)
		m.run("podman", "kill", appPrefix+first.ID)
		waitAtMost(t, 30*time.Second, "the app that ended has another container", func() bool {
			now := m.container(first)
			return now != "" && now != before
		})
		waitAtMost(t, 10*time.Second, "the apps reach each other", func() bool {
			there, err := m.fetch(web, "http://first:8080")
			back, backErr := m.fetch(first, "http://web:8080")
			return err == nil && backErr == nil && there == "hello" && back == "hello"
		})
	}
}

// checkRange checks that the user and group IDs of an app are the ones of the range of
// its project.
func (m *podmanMachine) checkRange(of app, idRange int) {
	m.t.Helper()
	process := "/proc/" + m.inspect(of, "{{.State.Pid}}")
	first := 1 + idRange*65536 // the ID 0 of Podman is the user itself
	for _, kind := range []string{"uid_map", "gid_map"} {
		content, err := os.ReadFile(filepath.Join(process, kind))
		if err != nil {
			m.t.Fatal(err)
		}
		want := fmt.Sprintf("0 %d 65536", idOnMachine(m.t, m.run("podman", "unshare", "cat", "/proc/self/"+kind), first))
		if got := strings.Join(strings.Fields(string(content)), " "); got != want {
			m.t.Errorf("the %s of the app is %q, want %q", kind, got, want)
		}
	}
}

func TestPodmanAppIsKeptApartFromTheMachine(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	created := admin.createdApp("blog/web", "--image", image)

	m.checkRange(created, admin.projects()[0].IDRange)
	if status := m.run("cat", "/proc/"+m.inspect(created, "{{.State.Pid}}")+"/status"); !strings.Contains(status, "NoNewPrivs:\t1\n") {
		t.Errorf("the app can gain privileges:\n%s", status)
	}
}

func TestPodmanAppThatEndsBeforeItIsReadyFails(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ code, after string }{
		"at once":         {"3", "0s"},
		"after 7 seconds": {"0", "7s"}, // systemd forgets a service that ended well
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", appImage{command: []string{"end", test.code, test.after}})

			r := admin.createApp("blog/web", "--image", image)
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if want := "with the exit code " + test.code + "."; !strings.Contains(r.stderr, want) {
				t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
			}
			failed := readJSON[app](admin, "app", "show", "blog/web")
			if want := "failed"; failed.State != want {
				t.Errorf("the app is %s, want %s", failed.State, want)
			}
			if failed.Revision == nil {
				t.Fatal("there is no revision")
			}
			if failed.Revision.Number != 1 {
				t.Errorf("the revision is %d, want 1", failed.Revision.Number)
			}
			if failed.Revision.Ready {
				t.Error("the revision is ready")
			}
			state := m.property(failed, "ActiveState")
			if state != "failed" && state != "inactive" {
				t.Errorf("the service of the app is %s", state)
			}
			if strings.Contains(m.unitOf(failed.ID), "[Install]") {
				t.Error("the app that failed starts with the machine")
			}
		})
	}
}

func TestPodmanImageThatAnAppCannotUseIsRefused(t *testing.T) {
	t.Parallel()
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	for name, test := range map[string]struct {
		image  *appImage // nil if the registry does not have it
		reason string
	}{
		"because it does not exist":                   {nil, "does not exist"},
		"because it is for another architecture":      {&appImage{architecture: other}, "has no version for " + runtime.GOARCH},
		"because no version is for this architecture": {&appImage{architecture: other, inIndex: true}, "has no version for " + runtime.GOARCH},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			registry, image := m.startRegistry(), m.name+"/app:1"
			if test.image != nil {
				image = registry.push("1", *test.image)
			}

			r := admin.createApp("blog/web", "--image", image)
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if !strings.Contains(r.stderr, test.reason) {
				t.Errorf("app create printed %q, want it to say %q", r.stderr, test.reason)
			}
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if found := m.traces(m.projects[0]); found != "" {
				t.Errorf("the machine has this, want nothing:\n%s", found)
			}
		})
	}
}

func TestPodmanAppsReachOnlyTheOnesOfTheirProject(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	apps := m.createServing(admin, "blog/web", "blog/db", "shop/db", "shop/site")

	for name, test := range map[string]struct{ from, address, answer string }{ //nolint:paralleltest // the cases share a server
		"an app of its project by name":                  {"blog/web", "http://db:8080", "blog/db"},
		"an app of another project from there":           {"shop/site", "http://db:8080", "shop/db"},
		"an app of its project by address":               {"blog/web", m.addressOf(apps["blog/db"]), "blog/db"},
		"an app of another project by name":              {"blog/web", "http://site:8080", ""},
		"an app of another project by address":           {"blog/web", m.addressOf(apps["shop/db"]), ""},
		"an app of the first project from the other one": {"shop/db", m.addressOf(apps["blog/web"]), ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := m.in(t).fetch(apps[test.from], test.address)
			if test.answer == "" {
				if err == nil {
					t.Errorf("%s reaches %s of another project, which answers %q", test.from, test.address, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s does not reach %s: %v", test.from, test.address, err)
			}
			if got != test.answer {
				t.Errorf("%s receives %q from %s, want %q", test.from, got, test.address, test.answer)
			}
		})
	}
}

func TestPodmanProjectsStayApartWhenAnotherOneStops(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	m.useIptables() // where the end of one network opens the others
	_, admin, _ := m.joinWithProjects("blog", "shop", "docs")
	apps := m.createServing(admin, "blog/web", "shop/web", "docs/web")

	m.run("systemctl", "--user", "stop", appPrefix+apps["docs/web"].ID)
	for from, to := range map[string]string{"blog/web": "shop/web", "shop/web": "blog/web"} { //nolint:paralleltest // the cases share a server
		t.Run(from+" and "+to, func(t *testing.T) {
			m := m.in(t)
			got, err := m.fetch(apps[from], "http://web:8080")
			if err != nil {
				t.Errorf("it does not reach itself: %v", err)
			}
			if got != from {
				t.Errorf("it answers %q to itself, want %q", got, from)
			}
			if got, err := m.fetch(apps[from], m.addressOf(apps[to])); err == nil {
				t.Errorf("it reaches the app of another project, which answers %q", got)
			}
		})
	}
}

func TestPodmanRangeThatAnotherProjectLeftIsRefused(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	number := strconv.Itoa(admin.projects()[0].IDRange)
	m.run("podman", "network", "create", "--label", "nori.project=removed", "--label", "nori.id-range="+number, m.name)

	r := admin.createApp("blog/web", "--image", image)
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "Remove it from the machine first: the network " + m.name; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
	if found := m.traces(m.projects[0]); found != "" {
		t.Errorf("the machine has this, want nothing:\n%s", found)
	}
	m.run("podman", "network", "rm", m.name)
	if r := admin.createApp("blog/web", "--image", image); r.exitCode != 0 {
		t.Errorf("once the machine has nothing of the other project, app create exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestPodmanContainerWithTheNameOfAnAppIsNotReplaced(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	release := registry.hold()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", image, "--no-wait")
	name := appPrefix + started.AppID
	t.Cleanup(func() {
		if _, err := m.try("podman", "rm", "--force", "--ignore", "--time", "0", name); err != nil {
			t.Error(err)
		}
	})
	id := m.run("podman", "run", "--detach", "--name", name, m.createImage(), "sleep", "infinity")

	release()
	waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	ended := admin.operation(started.ID)
	if want := "failed"; ended.Result != want {
		t.Errorf("the operation has %s, want %s", ended.Result, want)
	}
	if want := "the container " + name; !strings.Contains(ended.Reason, want) {
		t.Errorf("the reason is %q, want it to name %q", ended.Reason, want)
	}
	if now := m.run("podman", "ps", "--no-trunc", "--filter", "name="+name, "--format", "{{.ID}}"); now != id {
		t.Errorf("the container that runs is %q, want the same one, %q", now, id)
	}
}

func TestPodmanAppGoesOnRunningWithoutNori(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, agent := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	created := admin.createdApp("blog/web", "--image", image)
	running := func() string { return m.inspect(created, "{{.State.Status}} {{.State.Pid}} {{.State.StartedAt}}") }
	before := running()

	agent.stop()
	s.stop()
	if after := running(); after != before {
		t.Errorf("the app was %q, and is %q after nori stopped", before, after)
	}
	if got, err := m.fetch(created, "http://web:8080"); err != nil {
		t.Fatalf("the app does not answer without nori: %v", err)
	} else if got != "hello" {
		t.Errorf("the app answers %q without nori, want hello", got)
	}
}
