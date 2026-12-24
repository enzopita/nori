package test

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// forgottenMachine is what nori says about a machine that it forgot.
type forgottenMachine struct {
	Name       string           `json:"name"`
	Apps       []forgottenThing `json:"apps"`
	Volumes    []forgottenThing `json:"volumes"`
	Operations []string         `json:"operations"`
}

type forgottenThing struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Name    string `json:"name"`
}

// leaves stops the agent of the machine web, and waits until the server notices.
func (i *interruption) leaves() {
	i.t.Helper()
	i.agent.stop()
	i.admin.waitForMachine("web", false)
}

// forgetMachine forgets the machine web.
func (c *computer) forgetMachine() {
	c.t.Helper()
	if r := c.nori("", "machine", "forget", "web", "--yes"); r.exitCode != 0 {
		c.t.Fatalf("machine forget exited with %d: %s", r.exitCode, r.stderr)
	}
}

// forgetsMachine is the body of the request that forgets the machine web with what it has
// now.
func (c *computer) forgetsMachine() string {
	c.t.Helper()
	response := newTool(c.t, c.server).call("GET", "/api/v1/machines/web/contents", "Bearer "+c.server.token())
	seen := regexp.MustCompile(`"seen":"[0-9a-f]{64}"`).FindString(readAll(c.t, response))
	if seen == "" {
		c.t.Fatal("the server does not say what the machine has")
	}
	return "{" + seen + "}"
}

func TestMachineInUseIsNotRemoved(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t) // blog/web with the volume pages, and data without an app
	web.deletesVolumesWith(waitsToGoOn)
	deleting := readJSON[appOperation](admin, "volume", "delete", "blog/data", "--yes", "--no-wait")
	start := len(admin.auditLog())

	r := admin.nori("", "machine", "remove", "web", "--json")
	if r.exitCode != exitConflict {
		t.Errorf("machine remove exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	refused := parseFailure(t, r.stderr)
	if want := "in-use"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	for _, want := range []string{"blog/web", "blog/data", "blog/pages", deleting.ID, "nori machine forget web"} {
		if !strings.Contains(refused.Error, want) {
			t.Errorf("printed %q, want it to have %s", refused.Error, want)
		}
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-machine", Target: "web", Result: "denied"},
	})

	web.goesOn()
	waitUntil(t, "the volume is deleted", func() bool { return admin.operation(deleting.ID).EndedAt != "" })
	if a := admin.appNow(); a.State != "running" {
		t.Errorf("the app is %s, want running, as before", a.State)
	}
	admin.changed("remove", "blog/web")
	answered := admin.nori("", "machine", "remove", "web")
	if answered.exitCode != exitConflict {
		t.Errorf("with only a volume, machine remove exited with %d, want %d: %s", answered.exitCode, exitConflict, answered.stderr)
	}
	if want := "blog/pages"; !strings.Contains(answered.stderr, want) {
		t.Errorf("with only a volume, machine remove printed %q, want it to say %q", answered.stderr, want)
	}
	if r := admin.operate("volume", "delete", "blog/pages", "--yes"); r.exitCode != 0 {
		t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.removeMachine("web") // which does not ask
	if left := admin.machines(); len(left) != 0 {
		t.Errorf("the server has the machines %+v, want none", left)
	}
}

func TestMachineThatIsOfflineIsForgotten(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	forgotten := i.admin.createdApp("blog/web", "--port", "80", "--volume", "data:/data", "--variable", "PASSWORD=${PASSWORD}")
	i.leaves()
	left, start := slices.Concat(i.web.traces(), i.web.keptVolumes()), len(i.admin.auditLog())

	r := i.admin.nori("", "machine", "forget", "web", "--yes")
	if r.exitCode != 0 {
		t.Fatalf("machine forget exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Forgot the machine web. Its containers go on running, but Nori does not manage what it has anymore:\n  Apps:       blog/web\n  Volumes:    blog/data\n  Operations: -\n"; r.stdout != want {
		t.Errorf("machine forget printed %q, want %q", r.stdout, want)
	}
	checkEntries(t, i.admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "forget-machine", Target: "web", Result: "success"},
	})
	if machines, apps, volumes := i.admin.machines(), i.admin.apps(), i.admin.volumes(); len(machines)+len(apps)+len(volumes) != 0 {
		t.Errorf("the server has the machines %+v, the apps %+v and the volumes %+v, want none", machines, apps, volumes)
	}
	if len(left) == 0 {
		t.Error("the machine had nothing before")
	}
	if now := slices.Concat(i.web.traces(), i.web.keptVolumes()); !slices.Equal(now, left) {
		t.Errorf("the machine has %v, want %v, as before", now, left)
	}
	again := i.web.startAgentOffline()
	checkRefusedMachine(t, again.exitCode(), again.stderr.String())

	// What the app held is free, and only the history has it.
	if r := i.admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
		t.Errorf("secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
	o := i.admin.operation(forgotten.Revision.Operation)
	if o.Result != "succeeded" {
		t.Errorf("the operation that created the app has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if o.AppID != forgotten.ID {
		t.Errorf("the operation that created the app has the ID of the app %s, want %s", o.AppID, forgotten.ID)
	}
	if o.Machine != "web" {
		t.Errorf("the operation that created the app has the machine %q, want web", o.Machine)
	}
	newMachine(t, "5.4.2").join(i.admin, "web")
	created := i.admin.createdApp("blog/web", "--volume", "data:/data")
	if created.ID == forgotten.ID {
		t.Errorf("the new app has the ID %s, want another one than %s", created.ID, forgotten.ID)
	}
	if created.Volumes[0].ID == forgotten.Volumes[0].ID {
		t.Errorf("the volume has the ID %s, want another one than %s", created.Volumes[0].ID, forgotten.Volumes[0].ID)
	}
	i.admin.checkFree(forgotten.Ports)
	if r := i.admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestForgettingAMachineAsksInATerminal(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		keys    string
		forgets bool
	}{
		"and takes yes":     {"yes\n", true},
		"and takes no":      {"no\n", false},
		"and takes nothing": {"\n", false},
		"and takes Ctrl+D":  {"\x04", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createdApp("blog/web", "--volume", "data:/data")
			i.leaves()

			term := i.admin.openTerminal("machine", "forget", "web")
			term.waitFor("[y/N] ")
			screen := term.screen.String()
			for _, want := range []string{`Apps: +blog/web`, `Volumes: +blog/data`, `Operations: +-`, `containers go on running`, `nothing is deleted there`} {
				if !regexp.MustCompile(want).MatchString(screen) {
					t.Errorf("the terminal asks without %q:\n%s", want, screen)
				}
			}
			if strings.Contains(screen, "is online") {
				t.Errorf("the terminal says that the machine is online:\n%s", screen)
			}
			term.typeKeys(test.keys)
			if code := term.exitCode(); (code == 0) != test.forgets {
				t.Errorf("machine forget exited with %d:\n%s", code, term.screen.String())
			}
			left := 1 // the machine, and its app
			if test.forgets {
				left = 0
			}
			if machines := i.admin.machines(); len(machines) != left {
				t.Errorf("the server has the machines %+v, want %d", machines, left)
			}
			if apps := i.admin.apps(); len(apps) != left {
				t.Errorf("the server has the apps %+v, want %d", apps, left)
			}
		})
	}
}

func TestForgettingAMachineNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	start := len(admin.auditLog())
	r := admin.nori("yes\n", "machine", "forget", "web", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("machine forget exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
	}
	if got, want := parseFailure(t, r.stderr).Code, "confirmation-needed"; got != want {
		t.Errorf("machine forget has the code %q, want %q", got, want)
	}
	if len(admin.machines()) != 1 {
		t.Error("the machine was forgotten")
	}
	checkEntries(t, admin.auditLog()[start:], nil)
}

func TestForgettingAMachineAsksAgainWhenItGotSomething(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		add   []string
		shown string
	}{
		"like an app":       {[]string{"app", "create", "blog/api", "--image", "nginx"}, `Apps: +blog/api, blog/web`},
		"like a volume":     {[]string{"app", "change", "blog/web", "--volume", "data:/data"}, `Volumes: +blog/data`},
		"like an operation": {[]string{"app", "change", "blog/web", "--image", "nginx:2", "--no-wait"}, `Operations: +[a-z0-9]{12}.*abandoned`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web")
			term := admin.openTerminal("machine", "forget", "web")
			term.waitFor("[y/N] ")
			if screen := term.screen.String(); !strings.Contains(screen, "nori machine remove") {
				t.Errorf("the machine is online, and the terminal does not say what else can be done:\n%s", screen)
			}
			if slices.Contains(test.add, "--no-wait") {
				defer web.holdsDownloads()()
			}
			if r := admin.nori("", test.add...); r.exitCode != 0 {
				t.Fatalf("nori %v exited with %d: %s", test.add, r.exitCode, r.stderr)
			}

			term.typeKeys("yes\n")
			asks := regexp.MustCompile(`(?s)\[y/N\] .*Nothing was forgotten.*` + test.shown + `.*\[y/N\] $`)
			waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
			if len(admin.machines()) != 1 {
				t.Error("the machine was forgotten")
			}
			term.typeKeys("yes\n")
			if code := term.exitCode(); code != 0 {
				t.Errorf("after the second yes, machine forget exited with %d:\n%s", code, term.screen.String())
			}
			if len(admin.machines()) != 0 {
				t.Errorf("after the second yes, the server has the machines %+v, want none", admin.machines())
			}
		})
	}
}

func TestServerForgetsOnlyWhatWasSeen(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	seen := admin.forgetsMachine()
	admin.createdApp("blog/web")
	start := len(admin.auditLog())

	response := newTool(t, s).send(http.MethodPost, "/api/v1/machines/web/forget", "Bearer "+s.token(), strings.NewReader(seen))
	if response.StatusCode != http.StatusConflict {
		t.Errorf("the server answered the status code %d, want %d", response.StatusCode, http.StatusConflict)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("the server answered the code %q, want %q", got, want)
	}
	if got := len(admin.machines()); got != 1 {
		t.Errorf("the server has %d machines, want 1", got)
	}
	if got := len(admin.apps()); got != 1 {
		t.Errorf("the server has %d apps, want 1", got)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "forget-machine", Target: "web", Result: "denied"},
	})
}

func TestForgettingAMachineNeedsAdminOverTheInstallation(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	for name, client := range map[string]*computer{ //nolint:paralleltest // the cases share a server
		"admin over the project":        signedInWith(t, admin.createProjectToken("over-blog", "admin", "blog"), s),
		"operate over the installation": signedInWith(t, admin.createToken("operator", "operate"), s),
	} {
		t.Run(name, func(t *testing.T) {
			start := len(admin.in(t).auditLog())
			if r := client.in(t).nori("", "machine", "forget", "web", "--yes"); r.exitCode != exitDenied {
				t.Errorf("machine forget exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
			}
			denied := admin.in(t).auditLog()[start:]
			if len(denied) != 1 {
				t.Fatalf("the audit log has %+v, want one entry", denied)
			}
			if got := denied[0].Action; got != "forget-machine" {
				t.Errorf("the audit log has the action %q, want forget-machine", got)
			}
			if got := denied[0].Target; got != "web" {
				t.Errorf("the audit log has the target %q, want web", got)
			}
			if got := denied[0].Result; got != "denied" {
				t.Errorf("the audit log has the result %q, want denied", got)
			}
		})
	}
	if len(admin.machines()) != 1 {
		t.Error("the machine was forgotten")
	}
}

func TestForgottenMachineIsDescribedInJSON(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--volume", "data:/data")
	defer web.holdsDownloads()()
	changing := readJSON[appOperation](admin, "app", "change", "blog/web", "--image", "nginx:2", "--no-wait")

	left := readJSON[forgottenMachine](admin, "machine", "forget", "web", "--yes")
	if left.Name != "web" {
		t.Errorf("machine forget answered the name %q, want web", left.Name)
	}
	if want := []forgottenThing{{created.ID, "blog", "web"}}; !slices.Equal(left.Apps, want) {
		t.Errorf("machine forget answered the apps %+v, want %+v", left.Apps, want)
	}
	if want := []forgottenThing{{created.Volumes[0].ID, "blog", "data"}}; !slices.Equal(left.Volumes, want) {
		t.Errorf("machine forget answered the volumes %+v, want %+v", left.Volumes, want)
	}
	if want := []string{changing.ID}; !slices.Equal(left.Operations, want) {
		t.Errorf("machine forget answered the operations %q, want %q", left.Operations, want)
	}
}

func TestWhoFollowsALogHearsThatTheAppWasForgotten(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithApp(t)
	following := admin.followsLogs("--json")
	waitUntil(t, "the machine follows the log", func() bool { return web.followers() == 1 })

	admin.forgetMachine()
	if code := following.exitCode(); code != exitFailure {
		t.Errorf("app logs exited with %d, want %d", code, exitFailure)
	}
	if got, want := parseFailure(t, following.stderr.String()).Code, "app-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

// comesBack forgets the machine web while it is offline, and joins it again.
func (i *interruption) comesBack() {
	i.t.Helper()
	i.leaves()
	i.admin.forgetMachine()
	i.agent = i.web.join(i.admin, "web")
	i.admin.waitForMachine("web", true)
}

func TestForgottenMachineJoinsAgainAsANewOne(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	forgotten := i.admin.createdApp("blog/web", "--volume", "data:/data")
	name := appPrefix + forgotten.ID
	i.web.podmanLists([]byte(`[{"Names":["` + name + `"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + forgotten.ID + `"}}]`))
	listed := i.admin.containers().Containers[0]
	if listed.Name != name {
		t.Fatalf("before the machine was forgotten, the container has the name %q, want %q", listed.Name, name)
	}
	if listed.Kind != "app" {
		t.Fatalf("before the machine was forgotten, the container has the kind %q, want app", listed.Kind)
	}
	if listed.App != "web" {
		t.Fatalf("before the machine was forgotten, the container has the app %q, want web", listed.App)
	}
	i.comesBack()

	unmanaged := i.admin.containers().Containers[0]
	if unmanaged.Name != name {
		t.Errorf("the container has the name %q, want %q", unmanaged.Name, name)
	}
	if unmanaged.Kind != "unmanaged" {
		t.Errorf("the container has the kind %q, want unmanaged", unmanaged.Kind)
	}
	if unmanaged.App != "" {
		t.Errorf("the container has the app %q, want none", unmanaged.App)
	}
	if unmanaged.AppID != "" {
		t.Errorf("the container has the ID of the app %s, want none", unmanaged.AppID)
	}
	if apps, volumes := i.admin.apps(), i.admin.volumes(); len(apps)+len(volumes) != 0 {
		t.Errorf("the server has the apps %+v and the volumes %+v, want none", apps, volumes)
	}
}

// A container of the forgotten project could read what one of the new project writes,
// because both have the same user IDs (ADR 0013).
func TestMachineThatCameBackRefusesAnotherProjectWithTheSameRange(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	forgotten := i.admin.createdApp("blog/web", "--volume", "data:/data")
	i.leaves()
	i.admin.forgetMachine()
	if r := i.admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	i.server.stop()
	changeData(t, i.data, `WITH RECURSIVE numbers (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM numbers WHERE n < 255)
		INSERT INTO projects (id, name, id_range) SELECT 'other-' || n, 'other-' || n, n FROM numbers WHERE n NOT IN (SELECT id_range FROM projects)`)
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.createProject("shop") // with the only range that is free, the one of blog
	i.web.join(i.admin, "web")
	before := slices.Concat(i.web.traces(), i.web.keptVolumes())

	r := i.admin.createApp("shop/web", "--image", "nginx:1.29", "--json")
	if r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	reason := parseFailure(t, r.stderr).Error
	for _, want := range []string{"same range of user IDs", "Remove it from the machine first", appPrefix + forgotten.ID, volumePrefix + forgotten.Volumes[0].ID} {
		if !strings.Contains(reason, want) {
			t.Errorf("the operation failed because %q, want it to say %s", reason, want)
		}
	}
	if after := slices.Concat(i.web.traces(), i.web.keptVolumes()); !slices.Equal(after, before) {
		t.Errorf("the machine has %v, want %v, as before", after, before)
	}
}

// Both have the project in their labels, but only one of them belongs to it now.
func TestRemovedProjectLeavesWhatAForgottenMachineHad(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	forgotten := i.admin.createdApp("blog/web", "--volume", "data:/data", "--file", i.admin.personFile("a.conf", "a", 0o600)+":/a.conf")
	i.comesBack()
	i.admin.createdApp("blog/web", "--volume", "data:/data")
	before := slices.Concat(i.web.traces(), i.web.keptVolumes())

	r := i.admin.removeProject("blog", "--yes", "--delete-volumes")
	if r.exitCode != exitNotDone {
		t.Errorf("project remove exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if name := appPrefix + forgotten.ID; !strings.Contains(r.stderr, name) {
		t.Errorf("project remove printed %q, want it to say %q", r.stderr, name)
	}
	if after := slices.Concat(i.web.traces(), i.web.keptVolumes()); !slices.Equal(after, before) {
		t.Errorf("the machine has %v, want %v, as before", after, before)
	}

	i.web.removesAsTheGuideSays(forgotten.ID)
	if r := i.admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("without the container, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if left, want := slices.Concat(i.web.traces(), i.web.keptVolumes()), []string{volumePrefix + forgotten.Volumes[0].ID}; !slices.Equal(left, want) {
		t.Errorf("the machine has %v, want only the volume %v, which nobody confirmed", left, want)
	}
}

// removesAsTheGuideSays removes the unit and the files of an app, as a person does on the
// machine.
func (c *computer) removesAsTheGuideSays(id string) {
	c.t.Helper()
	if err := os.Remove(filepath.Join(c.systemd().quadlets(), appPrefix+id+".container")); err != nil {
		c.t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(c.home, ".local", "share", "nori-apps", id)); err != nil {
		c.t.Fatal(err)
	}
}
