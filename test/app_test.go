package test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// app is what nori says about one app.
type app struct {
	ID       string  `json:"id"`
	Project  string  `json:"project"`
	Name     string  `json:"name"`
	Machine  string  `json:"machine"`
	State    string  `json:"state"`
	Reason   string  `json:"state_reason"`
	Failures int     `json:"failures"`
	Drift    []drift `json:"drift"`
	Document struct {
		Image      string            `json:"image"`
		Entrypoint []string          `json:"entrypoint"`
		Command    []string          `json:"command"`
		Variables  map[string]string `json:"variables"`
		Files      []secretFile      `json:"secret_files"`
		Ports      []appPort         `json:"ports"`
		Health     struct {
			Test     []string `json:"test"`
			Disabled bool     `json:"disabled"`
		} `json:"health_check"`
		Dependencies []dependency `json:"dependencies"`
	} `json:"document"`
	Image    string         `json:"image"`
	Ports    []appPort      `json:"ports"`
	Volumes  []placedVolume `json:"volumes"`
	Revision *struct {
		Number    int    `json:"number"`
		Tried     bool   `json:"tried"`
		Ready     bool   `json:"ready"`
		Operation string `json:"operation"`
	} `json:"revision"`
	LastRun *struct {
		Operation string `json:"operation"`
		Result    string `json:"result"`
		EndedAt   string `json:"ended_at"`
	} `json:"last_run"`
}

// appOperation is what nori says about one operation.
type appOperation struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Project string `json:"project"`
	App     string `json:"app"`
	AppID   string `json:"app_id"`
	// Volume and VolumeID are of the one that the operation deletes.
	Volume   string    `json:"volume"`
	VolumeID string    `json:"volume_id"`
	Machine  string    `json:"machine"`
	Ports    []appPort `json:"ports"`
	Result   string    `json:"result"`
	Reason   string    `json:"reason"`
	Made     int       `json:"revision"`
	Exposed  []string  `json:"exposed_secrets"`
	BackTo   int       `json:"back_to"`
	Steps    []struct {
		Step string `json:"step"`
	} `json:"steps"`
	Volumes         []placedVolume `json:"volumes"`
	Unrestored      bool           `json:"unrestored"`
	EndedAt         string         `json:"ended_at"`
	Drift           []drift        `json:"drift"`
	CancelRequested bool           `json:"cancel_requested"`
	Secret          string         `json:"secret"`
	// Apps are the ones that use the secret that the operation replaces.
	Apps  []replacedApp `json:"apps"`
	Value string        `json:"value"` // of a secret, only if someone asked to see it
	Parts []struct {
		ID      string `json:"id"`
		App     string `json:"app"`
		Machine string `json:"machine"`
		Result  string `json:"result"`
		Reason  string `json:"reason"`
		Steps   []struct {
			Step string `json:"step"`
		} `json:"steps"`
	} `json:"parts"`
}

func (o appOperation) steps() []string {
	var steps []string
	for _, step := range o.Steps {
		steps = append(steps, step.Step)
	}
	return steps
}

func (c *computer) apps() []app {
	c.t.Helper()
	return readJSON[struct {
		Apps []app `json:"apps"`
	}](c, "app", "list").Apps
}

// operationPatience is how long an operation can take: the released nori gives an app
// 2 minutes to become ready.
const operationPatience = 3 * time.Minute

// operate runs a command that waits for an operation to its end, which can take
// longer than the other commands.
func (c *computer) operate(args ...string) result {
	c.t.Helper()
	return c.operateWith("", args...)
}

// operateWith is operate with stdin as the input of the command.
func (c *computer) operateWith(stdin string, args ...string) result {
	c.t.Helper()
	return c.noriWithin(operationPatience, stdin, args...)
}

// createApp runs nori app create to its end.
func (c *computer) createApp(args ...string) result {
	c.t.Helper()
	return c.operate(append([]string{"app", "create"}, args...)...)
}

// createdApp creates an app from an image that works, and returns it.
func (c *computer) createdApp(name string, args ...string) app {
	c.t.Helper()
	if r := c.createApp(append([]string{name, "--image", "nginx:1.29"}, args...)...); r.exitCode != 0 {
		c.t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	return readJSON[app](c, "app", "show", name)
}

// startsApp starts the operation that creates the app blog/web, and does not wait
// for it.
func (c *computer) startsApp(args ...string) appOperation {
	c.t.Helper()
	return readJSON[appOperation](c, append([]string{"app", "create", "blog/web", "--image", "nginx:1.29", "--no-wait"}, args...)...)
}

// operation returns an operation as it is now. Tests ask for it again and again until it is
// as they expect, so it comes from the API, without starting nori each time.
func (c *computer) operation(id string) appOperation {
	c.t.Helper()
	if c.server == nil || c.network != nil { // where the test itself reaches no server
		return readJSON[appOperation](c, "operation", "show", id)
	}
	if c.api == nil {
		c.api = newTool(c.t, c.server)
	}
	response := c.api.call(http.MethodGet, "/api/v1/operations/"+id, "Bearer "+c.token)
	answer := readAll(c.t, response)
	if response.StatusCode != http.StatusOK {
		c.t.Fatalf("the server answered %s about the operation %s: %s", response.Status, id, answer)
	}
	var o appOperation
	decode(c.t, answer, &o)
	return o
}

// holdsDownloads makes every download wait until the test calls release. One that
// still waits when the test ends, and takes its folder away, fails.
func (c *computer) holdsDownloads() (release func()) {
	c.t.Helper()
	c.pullsWith(waitsToGoOn)
	return c.goesOn
}

// waitsToGoOn is a script for a stand-in that waits until goesOn. It fails if the test
// ends before, and takes its folder away.
const waitsToGoOn = `until [ -e "$HOME/go-on" ]; do [ -e "$HOME" ] || exit 1; sleep 0.02; done`

func (c *computer) goesOn() {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.home, "go-on"), nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// waitForStep waits until an operation began a step.
func (c *computer) waitForStep(id, step string) {
	c.t.Helper()
	waitUntil(c.t, "the operation is "+step, func() bool { return slices.Contains(c.operation(id).steps(), step) })
}

// waitLongerForStep does what waitForStep does, for a step that the real Podman first has to
// download an image for, however busy the machine is.
func (c *computer) waitLongerForStep(id, step string) {
	c.t.Helper()
	waitAtMost(c.t, operationPatience, "the operation is "+step, func() bool {
		now := c.operation(id)
		if slices.Contains(now.steps(), step) {
			return true
		}
		if now.EndedAt != "" {
			c.t.Fatalf("the operation ended before it was %s: %s (%s)", step, now.Result, now.Reason)
		}
		return false
	})
}

// startServerWithMachine starts a server that has the machine web and the project
// blog, and returns it with the person who is signed in and the machine.
func startServerWithMachine(t *testing.T) (s *server, admin, web *computer) {
	t.Helper()
	s, admin = startServerAndSignIn(t)
	web = newMachine(t, "5.4.2")
	web.join(admin, "web")
	admin.createProject("blog")
	return s, admin, web
}

func TestAppIsCreatedFromAnImage(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)

	r := admin.createApp("blog/web", "--image", "nginx:1.29")
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the app blog/web on web, and it is running\n"; r.stdout != want {
		t.Errorf("app create printed %q, want %q", r.stdout, want)
	}
	if want := "Downloading nginx:1.29 on web\nStarting the container\nWaiting until the app is ready\n"; r.stderr != want {
		t.Errorf("app create showed the progress %q, want %q", r.stderr, want)
	}
	created := readJSON[app](admin, "app", "show", "blog/web")
	if created.State != "running" {
		t.Errorf("the app is %s, want running", created.State)
	}
	if want := "docker.io/library/nginx@" + digestOfImage; created.Image != want {
		t.Errorf("the app runs %s, want the exact version %s", created.Image, want)
	}
	if want := "nginx:1.29"; created.Document.Image != want {
		t.Errorf("the document has the image %q, want %q, as it was written", created.Document.Image, want)
	}
	if created.Revision == nil {
		t.Fatal("there is no revision")
	}
	if created.Revision.Number != 1 {
		t.Errorf("the revision is %d, want 1", created.Revision.Number)
	}
	if !created.Revision.Ready {
		t.Error("the revision is not ready")
	}
}

func TestAppGoesToTheMachineThatWasChosen(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	newMachine(t, "5.4.2").join(admin, "db")

	if created := admin.createdApp("blog/web", "--machine", "db"); created.Machine != "db" {
		t.Errorf("the app is on %s, want db", created.Machine)
	}
}

func TestAppNeedsAMachineThatTheServerCanTell(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")

	none := parseFailure(t, admin.createApp("blog/web", "--image", "nginx", "--json").stderr)
	if want := "machine-required"; none.Code != want {
		t.Errorf("without a machine, the code is %q, want %q", none.Code, want)
	}
	if want := "there is none yet"; !strings.Contains(none.Error, want) {
		t.Errorf("without a machine, it printed %q, want it to say %q", none.Error, want)
	}
	newMachine(t, "5.4.2").join(admin, "web")
	newMachine(t, "5.4.2").join(admin, "db")
	several := parseFailure(t, admin.createApp("blog/web", "--image", "nginx", "--json").stderr)
	if want := "machine-required"; several.Code != want {
		t.Errorf("with two machines, the code is %q, want %q", several.Code, want)
	}
	if want := "Choose one of these: db, web"; !strings.Contains(several.Error, want) {
		t.Errorf("with two machines, it printed %q, want it to say %q", several.Error, want)
	}
	unknown := parseFailure(t, admin.createApp("blog/web", "--image", "nginx", "--machine", "nothing", "--json").stderr)
	if want := "machine-not-found"; unknown.Code != want {
		t.Errorf("with an unknown machine, the code is %q, want %q", unknown.Code, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestAppNameFollowsTheRules(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, accepted := range map[string]bool{
		"web":                   true,
		"9lives":                true,
		"0xg":                   true,
		"a-b_c":                 true,
		"localhost-2":           true,
		strings.Repeat("a", 63): true,
		strings.Repeat("a", 64): false,
		"localhost":             false,
		"123":                   false,
		"0x10":                  false,
		"0x":                    false,
		"Web":                   false,
		"-web":                  false,
		"_web":                  false,
		"my.site":               false,
		"my site":               false,
		"web\nImage=other":      false,
		"":                      false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp("blog/"+name, "--image", "nginx:1.29", "--json")
			if accepted {
				if r.exitCode != 0 {
					t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
				}
				return
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.name"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
		})
	}
}

func TestAppNameNeedsTheOneOfItsProject(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"web", "blog/web/2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := parseFailure(t, admin.in(t).createApp(name, "--image", "nginx", "--json").stderr).Code, "invalid-command"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
}

func TestAppNameIsUniqueInItsProject(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	first := admin.createdApp("blog/web")
	start := len(admin.auditLog())

	taken := admin.createApp("blog/web", "--image", "nginx:1.30", "--json")
	if got, want := parseFailure(t, taken.stderr).Code, "app-name-taken"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	now := admin.apps()
	if len(now) != 1 {
		t.Fatalf("the apps are %+v, want one", now)
	}
	if now[0].ID != first.ID {
		t.Errorf("the app has the ID %s, want %s", now[0].ID, first.ID)
	}
	if now[0].Document.Image != first.Document.Image {
		t.Errorf("the app has the image %s, want %s", now[0].Document.Image, first.Document.Image)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Result: "denied"},
	})
	admin.createProject("shop")
	if other := admin.createdApp("shop/web"); other.ID == first.ID {
		t.Errorf("two apps have the ID %s", other.ID)
	}
}

func TestAppRefusesWhatIsNotAnImage(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, image := range map[string]string{
		"in uppercase":         "Nginx",
		"with a space":         "nginx 1.29",
		"with a line":          "nginx\nNetwork=host",
		"with an empty tag":    "private:",
		"with a percent sign":  "nginx%h",
		"that is an address":   "https://example.com/nginx",
		"that is empty":        "",
		"that is a whole file": strings.Repeat("a", 2000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp("blog/web", "--image", image, "--json")
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document.image"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if image != "" && strings.Contains(r.stderr, image) {
				t.Errorf("repeats what was written: %s", r.stderr)
			}
		})
	}
}

func TestDocumentRefusesAnOptionThatItDoesNotHave(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	body := `{"name":"web","document":{"image":"nginx","privileged":true}}`
	response := newTool(t, s).send(http.MethodPost, "/api/v1/projects/blog/apps", "Bearer "+s.token(), strings.NewReader(body))
	refused := parseFailure(t, readAll(t, response))
	if want := "invalid-request"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if got, want := locationsOf(refused), []string{"body.document.privileged"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

// What the real Podman says when it cannot download an image.
var failedDownloads = map[string]struct{ said, reason string }{
	"that does not exist":        {"manifest unknown", "the image docker.io/library/nginx:1.29 does not exist"},
	"that may be private":        {"requested access to the resource is denied", "does not exist, or it is private"},
	"for other architectures":    {`choosing an image from manifest list docker://nginx:1.29: no image found in image index for architecture "arm64"`, "has no version for "},
	"from a registry that fails": {"received unexpected HTTP status: 500 Internal Server Error", "the registry docker.io answered 500 Internal Server Error"},
}

func TestAppWhoseImageCannotBeDownloadedIsNotCreated(t *testing.T) {
	t.Parallel()
	for name, test := range failedDownloads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.pullsWith("echo 'Error: " + test.said + "' >&2; exit 125")
			start := len(admin.auditLog())

			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			refused := parseFailure(t, r.stderr)
			if want := "failed"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			for _, want := range []string{"the app blog/web was not created", test.reason} {
				if !strings.Contains(refused.Error, want) {
					t.Errorf("printed %q, want it to say %q", refused.Error, want)
				}
			}
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: refused.Operation, Result: "accepted"},
				{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: refused.Operation, Result: "failed"},
			})
		})
	}
}

func TestNameOfAnAppThatWasNotCreatedIsFreeForAnother(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125")
	failed := admin.startsApp()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(failed.ID).Result == "failed" })
	web.pullsWith("")

	if created := admin.createdApp("blog/web"); created.ID == failed.AppID {
		t.Errorf("the new app has the ID of the one that failed, %s", created.ID)
	}
}

func TestAppThatEndsAtOnceFails(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunApps()

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	refused := parseFailure(t, r.stderr)
	if want := "failed"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "It ended by itself once, with the exit code 3"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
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
	if failed.Revision.Operation != refused.Operation {
		t.Errorf("the operation of the revision is %q, want %q", failed.Revision.Operation, refused.Operation)
	}
	if shown := admin.nori("", "app", "show", "blog/web").stdout; !strings.Contains(shown, "Revision: 1 (not ready)\n") {
		t.Errorf("app show printed %q, want it to say that the revision is not ready", shown)
	}
	o := admin.operation(refused.Operation)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if o.Reason == "" {
		t.Error("the operation has no reason")
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
}

func TestAppThatKeepsFailingIsRestarting(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.endsApp(created.ID, 4)

	checkLines(t, admin.nori("", "app", "list").stdout,
		`^NAME +MACHINE +STATE +IMAGE +PORTS$`,
		`^blog/web +web +restarting \(failed 4 times\) +nginx:1\.29 +-$`,
	)
	if text, want := admin.nori("", "app", "show", "blog/web").stdout, "State:    restarting (failed 4 times)\n"; !strings.Contains(text, want) {
		t.Errorf("app show printed %q, want it to say %q", text, want)
	}
	failing := readJSON[app](admin, "app", "show", "blog/web")
	if want := "restarting"; failing.State != want {
		t.Errorf("the app is %s, want %s", failing.State, want)
	}
	if failing.Failures != 4 {
		t.Errorf("the app failed %d times, want 4", failing.Failures)
	}
}

func TestFailuresAreForgottenOnceTheAppRanForLongEnough(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	if created.Failures != 0 {
		t.Errorf("a new app failed %d times, want none", created.Failures)
	}
	web.startsAppAgain(created.ID, 4)

	var now app
	waitUntil(t, "the app is running", func() bool {
		now = readJSON[app](admin, "app", "show", "blog/web")
		return now.State == "running"
	})
	if now.Failures != 4 {
		t.Errorf("the app failed %d times right after it runs again, want 4", now.Failures)
	}
	waitUntil(t, "the failures are forgotten", func() bool { return readJSON[app](admin, "app", "show", "blog/web").Failures == 0 })
	if now := readJSON[app](admin, "app", "show", "blog/web"); now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
}

func TestAppsOfEveryMachineAreListed(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	second := newMachine(t, "5.4.2").join(admin, "db")
	admin.createProject("shop")
	admin.createdApp("shop/web", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db")
	admin.createdApp("blog/api", "--machine", "web")

	states := func() map[string]string {
		found := map[string]string{}
		for _, a := range admin.apps() {
			found[a.Project+"/"+a.Name+" on "+a.Machine] = a.State
		}
		return found
	}
	checkLines(t, admin.nori("", "app", "list").stdout,
		`^NAME +MACHINE +STATE +IMAGE +PORTS$`,
		`^blog/api +web +running +nginx:1\.29 +-$`,
		`^blog/db +db +running +nginx:1\.29 +-$`,
		`^shop/web +web +running +nginx:1\.29 +-$`,
	)
	second.stop()
	admin.waitForMachine("db", false)
	got := states()
	for name, want := range map[string]string{"blog/api on web": "running", "blog/db on db": "unknown", "shop/web on web": "running"} {
		if got[name] != want {
			t.Errorf("%s is %q once db is offline, want %s", name, got[name], want)
		}
	}
}

func TestAppListIsEmptyBeforeAnyApp(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	if r := admin.nori("", "app", "list", "--json"); r.stdout != `{"apps":[]}`+"\n" {
		t.Errorf("app list --json printed %q: %s", r.stdout, r.stderr)
	}
}

func TestProjectShowsItsAppsAndMachines(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	newMachine(t, "5.4.2").join(admin, "db")
	admin.createProject("shop")
	admin.createdApp("blog/web", "--machine", "web")
	admin.createdApp("blog/api", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db")

	shown := readJSON[project](admin, "project", "show", "blog")
	if want := []string{"api", "db", "web"}; !slices.Equal(shown.Apps, want) {
		t.Errorf("the project has the apps %v, want %v", shown.Apps, want)
	}
	if want := []string{"db", "web"}; !slices.Equal(shown.Machines, want) {
		t.Errorf("the project has the machines %v, want %v", shown.Machines, want)
	}
	if text, want := admin.nori("", "project", "show", "blog").stdout, "Apps:     api, db, web\nMachines: db, web\n"; !strings.HasSuffix(text, want) {
		t.Errorf("project show printed %q, want it to end with %q", text, want)
	}
	checkLines(t, admin.nori("", "project", "list").stdout,
		`^NAME +ID +STATE +APPS +MACHINES$`,
		`^blog +\S+ +active +api, db, web +db, web$`,
		`^shop +\S+ +active +- +-$`,
	)
}

func TestOfflineMachineRefusesAnAppAtOnce(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.join(admin, "web").stop()
	admin.waitForMachine("web", false)
	admin.createProject("blog")
	start := len(admin.auditLog())

	r := admin.nori("", "app", "create", "blog/web", "--image", "nginx:1.29", "--json")
	if r.exitCode != exitOffline {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitOffline)
	}
	refused := parseFailure(t, r.stderr)
	if want := "machine-offline"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := http.StatusServiceUnavailable; refused.Status != want {
		t.Errorf("the status is %d, want %d", refused.Status, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Result: "denied"},
	})

	// The machine does nothing about it when it is back. Another app that it creates
	// then shows that it had the time.
	web.startAgent("agent")
	admin.waitForMachine("web", true)
	admin.createdApp("blog/later")
	if apps := admin.apps(); len(apps) != 1 {
		t.Errorf("the server has the apps %+v, want only blog/later", apps)
	}
	if units := slices.DeleteFunc(web.traces(), func(name string) bool { return !strings.HasSuffix(name, ".container") }); len(units) != 1 {
		t.Errorf("the machine has the units %v, want only the one of blog/later", units)
	}
}

func TestAppNeedsAdminOverItsProject(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		permission, project string
		code                string
		exitCode            int
	}{
		"read over the project":     {"read", "blog", "permission-denied", exitDenied},
		"operate over the project":  {"operate", "blog", "permission-denied", exitDenied},
		"admin over another one":    {"admin", "shop", "project-not-found", exitFailure},
		"admin over the project":    {"admin", "blog", "", 0},
		"admin over no project":     {"admin", "", "project-not-found", exitFailure},
		"operate over another one":  {"operate", "shop", "project-not-found", exitFailure},
		"read over another project": {"read", "shop", "project-not-found", exitFailure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			admin.createProject("shop")
			client := signedInWith(t, admin.createProjectToken("client", test.permission, test.project), s)
			start := len(admin.auditLog())

			r := client.createApp("blog/web", "--image", "nginx:1.29", "--json")
			if r.exitCode != test.exitCode {
				t.Errorf("app create exited with %d, want %d: %s", r.exitCode, test.exitCode, r.stderr)
			}
			if test.exitCode == 0 {
				return
			}
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "client", Action: "create-app", Target: "blog/web", Result: "denied"},
			})
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestAppIsNotCreatedWithAnAccessTokenThatWasRevokedMeanwhile(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	leaked := admin.createProjectToken("leaked", "admin", "blog")
	start := len(admin.auditLog())

	body := `{"name":"web","document":{"image":"nginx"}}`
	got := newTool(t, s).postWhile("/api/v1/projects/blog/apps", "Bearer "+leaked, body, func() {
		if r := admin.nori("", "token", "revoke", "leaked"); r.exitCode != 0 {
			t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
		}
	})
	if want := "401 Unauthorized"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "leaked", Action: "create-app", Target: "blog/web", Result: "denied"},
	})
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestAppsOfOtherProjectsAreNotSeen(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createProject("shop")
	hidden, covered := admin.createdApp("blog/web"), admin.createdApp("shop/web")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "shop"), s)
	start := len(admin.auditLog())

	if apps := client.apps(); len(apps) != 1 {
		t.Fatalf("the access token sees the apps %+v, want one", apps)
	} else if apps[0].ID != covered.ID {
		t.Errorf("the access token sees the app %+v, want shop/web", apps[0])
	}
	for _, name := range []string{"blog/web", "nothing/web"} {
		if got, want := parseFailure(t, client.nori("", "app", "show", name, "--json").stderr).Code, "project-not-found"; got != want {
			t.Errorf("the code for %s is %q, want %q", name, got, want)
		}
	}
	for _, id := range []string{hidden.Revision.Operation, "nothing"} {
		if got, want := parseFailure(t, client.nori("", "operation", "show", id, "--json").stderr).Code, "operation-not-found"; got != want {
			t.Errorf("the code for the operation %s is %q, want %q", id, got, want)
		}
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "client", Action: "read-app", Target: "blog/web", Result: "denied"},
		{User: "admin", AccessTokenName: "client", Action: "read-app", Target: "nothing/web", Result: "denied"},
		{User: "admin", AccessTokenName: "client", Action: "read-operation", Target: hidden.Revision.Operation, Result: "denied"},
		{User: "admin", AccessTokenName: "client", Action: "read-operation", Target: "nothing", Result: "denied"},
	})
}

func TestMissingAppIsNotFound(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	if got, want := parseFailure(t, admin.nori("", "app", "show", "blog/nothing", "--json").stderr).Code, "app-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

func TestContainersOfAppsAreSeenByWhoeverSeesTheApps(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	blog, shop := admin.createdApp("blog/web"), admin.createdApp("shop/db")
	web.podmanLists([]byte(`[
		{"Names":["` + appPrefix + blog.ID + `"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + blog.ID + `"}},
		{"Names":["` + appPrefix + shop.ID + `"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + shop.ID + `"}},
		{"Names":["copy"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + shop.ID + `"}},
		{"Names":["` + appPrefix + `aaaaaaaaaaaa"],"Image":"nginx","State":"running","Labels":{"nori.app":"aaaaaaaaaaaa"}},
		{"Names":["site"],"Image":"nginx","State":"running","Labels":null}
	]`))

	kinds := func(c *computer) map[string]string {
		found := map[string]string{}
		for _, listed := range c.containers().Containers {
			found[listed.Name] = strings.TrimSpace(listed.Kind + " " + listed.Project + " " + listed.App + " " + listed.AppID)
		}
		return found
	}
	got, want := kinds(admin), map[string]string{
		appPrefix + blog.ID:        "app blog web " + blog.ID,
		appPrefix + shop.ID:        "app shop db " + shop.ID,
		"copy":                     "unmanaged",
		appPrefix + "aaaaaaaaaaaa": "unmanaged",
		"site":                     "unmanaged",
	}
	if !maps.Equal(got, want) {
		t.Errorf("the containers are %v, want %v", got, want)
	}
	client := signedInWith(t, admin.createProjectToken("client", "read", "shop"), s)
	if got, want := kinds(client), map[string]string{appPrefix + shop.ID: "app shop db " + shop.ID}; !maps.Equal(got, want) {
		t.Errorf("an access token for shop sees the containers %v, want %v", got, want)
	}
	if text, want := client.nori("", "container", "list").stdout, regexp.MustCompile(`(?m) app shop/db$`); !want.MatchString(text) {
		t.Errorf("container list printed %q, want it to match %s", text, want)
	}
}

// It is so while the machine starts.
func TestAppThatSystemdStartsAfterAnotherOneIsStarting(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.queuesApp(created.ID)
	now := admin.appNow()
	if now.State != "starting" {
		t.Errorf("the app is %s, want starting", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}
