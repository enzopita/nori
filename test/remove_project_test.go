package test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// startServerWithTwoMachines starts a server that has the machines db and web, and the
// project blog without any app.
func startServerWithTwoMachines(t *testing.T) (admin, db, web *computer) {
	t.Helper()
	_, admin, web = startServerWithMachine(t)
	db = newMachine(t, "5.4.2")
	db.join(admin, "db")
	return admin, db, web
}

// removeProject runs nori project remove to its end.
func (c *computer) removeProject(args ...string) result {
	c.t.Helper()
	return c.operate(append([]string{"project", "remove"}, args...)...)
}

// removesProject is the request that removes the project blog with what it has now, unless
// it has volumes.
func (c *computer) removesProject() change {
	c.t.Helper()
	const blog = "/api/v1/projects/blog"
	response := newTool(c.t, c.server).call("GET", blog+"/contents", "Bearer "+c.server.token())
	var contents struct {
		Seen string `json:"seen"`
	}
	if err := json.Unmarshal([]byte(readAll(c.t, response)), &contents); err != nil {
		c.t.Fatal(err)
	}
	return change{"DELETE", blog + "?seen=" + contents.Seen, ""}
}

func TestRemovedProjectLeavesNothing(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/web", "--machine", "web", "--variable", "PASSWORD=${PASSWORD}", "--file", admin.personFile("a.conf", "a", 0o600)+":/a.conf")
	admin.createdApp("blog/api", "--machine", "web")
	admin.changed("stop", "blog/api")
	admin.createdApp("blog/db", "--machine", "db")
	start := len(admin.auditLog())

	r := admin.removeProject("blog", "--yes")
	if r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Removed the project blog, with all that it had on db and web\n"; r.stdout != want {
		t.Errorf("project remove printed %q, want %q", r.stdout, want)
	}
	if traces := slices.Concat(db.traces(), web.traces()); len(traces) != 0 {
		t.Errorf("the machines have %v, want nothing", traces)
	}
	if projects := admin.projects(); len(projects) != 0 {
		t.Errorf("the server has the projects %+v, want none", projects)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	entries := admin.auditLog()[start:]
	if len(entries) == 0 {
		t.Fatal("the audit log has nothing of the removal")
	}
	if entries[0].Operation == "" {
		t.Fatalf("the audit log has %+v, want the operation", entries)
	}
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Operation: entries[0].Operation, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Operation: entries[0].Operation, Result: "succeeded"},
	})
}

func TestProjectWithoutAppsIsRemovedAtOnce(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	start := len(admin.auditLog())

	r := admin.removeProject("blog", "--yes")
	if want := "Removed the project blog\n"; r.stdout != want {
		t.Errorf("project remove printed %q, want %q%s", r.stdout, want, r.stderr)
	}
	if projects := admin.projects(); len(projects) != 0 {
		t.Errorf("the server has the projects %+v, want none", projects)
	}
	entries := admin.auditLog()[start:]
	if len(entries) == 0 {
		t.Fatal("the audit log has nothing of the removal")
	}
	if entries[0].Operation == "" {
		t.Fatalf("the audit log has %+v, want the operation", entries)
	}
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Operation: entries[0].Operation, Result: "succeeded"},
	})
}

// Nothing that nori prints tells what was deleted from what no project has.
func TestServerForgetsWhatNobodyMaySeeOfARemovedProject(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	admin.signIn(admin.startServer("--data", data))
	for _, name := range []string{"blog", "shop"} {
		admin.createProject(name)
		admin.addRegistryCredential(name, "ghcr.io", "octocat", "secret")
		admin.createSecret(name+"/PASSWORD", secretValue)
	}

	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if got := countInData(t, data, `SELECT count(*) FROM registry_credentials`); got != 1 {
		t.Errorf("the server has %d credentials, want only the one of the other project", got)
	}
	if got := countInData(t, data, `SELECT count(*) FROM secrets WHERE sealed_value IS NOT NULL`); got != 1 {
		t.Errorf("the server has the values of %d secrets, want only the one of the other project", got)
	}
}

func TestAppsThatOthersDependOnAreRemovedWithTheRest(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db")
	admin.createdApp("blog/api", "--depends-on", "db")
	admin.createdApp("blog/web", "--depends-on", "api")
	if r := admin.change("remove", "blog/db"); r.exitCode != exitConflict {
		t.Fatalf("removing only blog/db exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}

	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}

func TestPortsOfARemovedProjectAreFree(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	port := fmt.Sprintf("%d:80", freePort(t))
	admin.createdApp("blog/web", "--port", port)
	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}

	admin.createProject("shop")
	if r := admin.createApp("shop/web", "--image", "nginx:1.29", "--port", port); r.exitCode != 0 {
		t.Errorf("an app of another project with the same port exited with %d: %s", r.exitCode, r.stderr)
	}
}

// removedAll reports whether the project blog was removed, which has something on these
// machines, and fails if only a part of it was.
func (c *computer) removedAll(machines ...*computer) bool {
	c.t.Helper()
	var left []string
	for _, machine := range machines {
		left = append(left, append(machine.traces(), machine.keptVolumes()...)...)
	}
	removed := len(c.projects()) == 0
	if removed != (len(left) == 0) {
		c.t.Errorf("removed the project: %t, and its machines have %v", removed, left)
	}
	return removed
}

func TestRemovingAProjectAsksInATerminal(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args    []string
		keys    []string // for each question
		removes bool
	}{
		"and takes yes, also for the volumes":      {nil, []string{"yes\n", "yes\n"}, true},
		"and takes no":                             {nil, []string{"no\n"}, false},
		"and takes no for the volumes":             {nil, []string{"yes\n", "no\n"}, false},
		"and takes nothing for the volumes":        {nil, []string{"yes\n", "\n"}, false},
		"only once if the volumes were confirmed":  {[]string{"--delete-volumes"}, []string{"yes\n"}, true},
		"although only the volumes were confirmed": {[]string{"--delete-volumes"}, []string{"no\n"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, db, web := startServerWithTwoMachines(t)
			admin.createdApp("blog/web", "--machine", "web")
			admin.createdApp("blog/db", "--machine", "db", "--volume", "data:/data")

			term := admin.openTerminal(append([]string{"project", "remove", "blog"}, test.args...)...)
			for i, keys := range test.keys {
				waitUntil(t, "it asks", func() bool { return strings.Count(term.screen.String(), "[y/N] ") == i+1 })
				term.typeKeys(keys)
			}
			if code := term.exitCode(); (code == 0) != test.removes {
				t.Errorf("project remove exited with %d:\n%s", code, term.screen.String())
			}
			if removed := admin.removedAll(db, web); removed != test.removes {
				t.Errorf("removed the project: %t, want %t", removed, test.removes)
			}
		})
	}
}

func TestRemovingAProjectShowsWhatItHas(t *testing.T) {
	t.Parallel()
	admin, _, _ := startServerWithTwoMachines(t)
	admin.createdApp("blog/web", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db", "--volume", "data:/data")
	if r := admin.nori("secret", "registry", "add", "blog", "ghcr.io", "--user", "octocat"); r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.createSecret("blog/TOKEN", secretValue)
	admin.createSecret("blog/PASSWORD", secretValue)

	term := admin.openTerminal("project", "remove", "blog")
	term.waitFor("[y/N] ")
	checkLines(t, strings.ReplaceAll(term.screen.String(), "\r", ""),
		`^This removes the project blog `, `^  Machines: +db, web$`, `^  Apps: +db on db, web on web$`, `^  Volumes: +data on db$`,
		`^  Secrets: +PASSWORD, TOKEN$`,
		`^  Registry credentials: +ghcr\.io$`, `^Remove it\? \[y/N\] $`)
	term.typeKeys("yes\n")
	term.waitFor("Its volumes go with all their data: data on db.")
}

func TestVolumesOfAProjectNeedTheirOwnConfirmation(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db", "--volume", "data:/data")
	start := len(admin.auditLog())

	r := admin.removeProject("blog", "--yes", "--json")
	refused := parseFailure(t, r.stderr)
	if want := "volumes-not-confirmed"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	for _, want := range []string{"the project has volumes (data)", "their data would be lost", "--delete-volumes"} {
		if !strings.Contains(refused.Error, want) {
			t.Errorf("printed %q, want it to say %q", refused.Error, want)
		}
	}
	if admin.removedAll(web) {
		t.Error("the project was removed")
	}
	if state := readJSON[app](admin, "app", "show", "blog/db").State; state != "running" {
		t.Errorf("the app is %s, want running", state)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Result: "denied"},
	})
	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Errorf("with --delete-volumes, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}

func TestRemovingAProjectNeedsYesOutsideATerminal(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for _, args := range [][]string{{"blog", "--json"}, {"blog", "--delete-volumes", "--json"}} { //nolint:paralleltest // the cases share a server
		t.Run("project remove "+strings.Join(args, " "), func(t *testing.T) {
			admin := admin.in(t)
			r := admin.nori("yes\n", append([]string{"project", "remove"}, args...)...)
			if got, want := parseFailure(t, r.stderr).Code, "confirmation-needed"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
	if projects := admin.projects(); len(projects) != 1 {
		t.Errorf("the server has the projects %+v, want blog", projects)
	}
}

func TestProjectWithAnOfflineMachineIsNotRemoved(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	db := newMachine(t, "5.4.2")
	agent := db.join(admin, "db")
	admin.createdApp("blog/web", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db")
	agent.stop()
	admin.waitForMachine("db", false)
	before := web.traces()

	r := admin.removeProject("blog", "--yes", "--json")
	if r.exitCode != exitOffline {
		t.Errorf("project remove exited with %d, want %d", r.exitCode, exitOffline)
	}
	refused := parseFailure(t, r.stderr)
	if want := "machine-offline"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "db is not"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
	if traces := web.traces(); !slices.Equal(traces, before) {
		t.Errorf("the machine web has %v, want %v", traces, before)
	}
}

func TestRemovingAProjectAsksAgainWhenItGotSomething(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		add   []string
		shown string
	}{
		"like an app":                {[]string{"app", "create", "blog/api", "--image", "nginx"}, `Apps: +api on web, web on web`},
		"like a volume":              {[]string{"app", "change", "blog/web", "--volume", "data:/data"}, `Volumes: +data on web`},
		"like a secret":              {[]string{"secret", "create", "blog/TOKEN"}, `Secrets: +TOKEN`},
		"like a registry credential": {[]string{"registry", "add", "blog", "ghcr.io", "--user", "octocat"}, `Registry credentials: +ghcr\.io`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web")
			term := admin.openTerminal("project", "remove", "blog")
			term.waitFor("[y/N] ")
			if r := admin.nori("secret", test.add...); r.exitCode != 0 {
				t.Fatalf("nori %v exited with %d: %s", test.add, r.exitCode, r.stderr)
			}

			term.typeKeys("yes\n")
			asks := regexp.MustCompile(`(?s)\[y/N\] .*Nothing was removed.*` + test.shown + `.*\[y/N\] $`)
			waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
			term.typeKeys("no\n")
			if code := term.exitCode(); code == 0 {
				t.Error("project remove exited with 0, although the answer was no")
			}
			if admin.removedAll(web) {
				t.Error("the project was removed")
			}
		})
	}
}

// changesToAProject are commands that would change the project blog, which has the app web,
// the volume data without an app, the secret PASSWORD and a credential for ghcr.io.
var changesToAProject = map[string][]string{
	"creating an app":        {"app", "create", "blog/api", "--image", "nginx"},
	"changing an app":        {"app", "change", "blog/web", "--image", "nginx:2"},
	"starting an app":        {"app", "start", "blog/web"},
	"stopping an app":        {"app", "stop", "blog/web"},
	"restarting an app":      {"app", "restart", "blog/web"},
	"running a job":          {"app", "run", "blog/web"}, // also for an app that is none
	"updating an image":      {"app", "update-image", "blog/web"},
	"going back":             {"app", "go-back", "blog/web", "1"},
	"applying an app again":  {"app", "apply", "blog/web"},
	"removing an app":        {"app", "remove", "blog/web", "--yes"},
	"deleting a volume":      {"volume", "delete", "blog/data", "--yes"},
	"creating a secret":      {"secret", "create", "blog/TOKEN"},
	"deleting a secret":      {"secret", "delete", "blog/PASSWORD", "--yes"},
	"adding a credential":    {"registry", "add", "blog", "quay.io", "--user", "octocat"},
	"replacing a credential": {"registry", "replace", "blog", "ghcr.io"},
	"removing a credential":  {"registry", "remove", "blog", "ghcr.io"},
}

// checkUnchangeable checks that every change to the project blog is refused with a code,
// and because of an operation if it is not empty.
func (c *computer) checkUnchangeable(code, operation string) {
	c.t.Helper()
	for name, args := range changesToAProject {
		c.t.Run(name, func(t *testing.T) {
			r := c.in(t).nori("secret", append(args, "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != code {
				t.Errorf("the code is %q, want %q", refused.Code, code)
			}
			if refused.Operation != operation {
				t.Errorf("the operation is %q, want %q", refused.Operation, operation)
			}
		})
	}
}

// checkAppIsOnlyStopped checks that blog/web, which its machine does not have anymore, is
// stopped and has no drift: Nori itself removed it, and nobody can apply it again.
func (c *computer) checkAppIsOnlyStopped() {
	c.t.Helper()
	now := c.appNow()
	if now.State != "stopped" {
		c.t.Errorf("the app is %s, want stopped", now.State)
	}
	if len(now.Drift) > 0 {
		c.t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}

// startServerWithFullProject starts a server with the machine web and a project that
// changesToAProject can change.
func startServerWithFullProject(t *testing.T) (admin, web *computer) {
	t.Helper()
	_, admin, web, _ = startServerWithUnusedVolume(t)
	if r := admin.nori("secret", "registry", "add", "blog", "ghcr.io", "--user", "octocat"); r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.createSecret("blog/PASSWORD", secretValue)
	return admin, web
}

// waitForPart waits until a machine began a step in its part of an operation.
func (c *computer) waitForPart(id, machine, step string) {
	c.t.Helper()
	waitUntil(c.t, "the machine "+machine+" is "+step, func() bool {
		for _, part := range c.operation(id).Parts {
			for _, begun := range part.Steps {
				if part.Machine == machine && begun.Step == step {
					return true
				}
			}
		}
		return false
	})
}

func TestProjectDoesNotChangeWhileItIsBeingRemoved(t *testing.T) {
	t.Parallel()
	admin, web := startServerWithFullProject(t)
	web.deletesVolumesWith(waitsToGoOn)
	removing := readJSON[appOperation](admin, "project", "remove", "blog", "--yes", "--delete-volumes", "--no-wait")
	admin.waitForPart(removing.ID, "web", "deleting")

	admin.checkUnchangeable("operation-running", removing.ID)
	if state := admin.projects()[0].State; state != "removing" {
		t.Errorf("the project is %s, want removing", state)
	}
	admin.checkAppIsOnlyStopped()
	if again := readJSON[appOperation](admin, "project", "remove", "blog", "--no-wait"); again.ID != removing.ID {
		t.Errorf("removing it again gave the operation %s, want %s, which goes on", again.ID, removing.ID)
	}
	following := start(t, admin.command(context.Background(), "project", "remove", "blog")) // which asks nothing, because it was asked
	waitUntil(t, "project remove follows the removal", func() bool {
		return strings.Contains(following.stderr.String(), "Deleting the volumes on web")
	})
	web.goesOn()
	if code := following.exitCode(); code != 0 {
		t.Errorf("project remove exited with %d: %s", code, following.stderr.String())
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}

func TestRemovalIsNotCancelled(t *testing.T) {
	t.Parallel()
	admin, web := startServerWithFullProject(t)
	web.deletesVolumesWith(waitsToGoOn)
	removing := readJSON[appOperation](admin, "project", "remove", "blog", "--yes", "--delete-volumes", "--no-wait")
	admin.waitForPart(removing.ID, "web", "deleting")
	start := len(admin.auditLog())
	check := func(when, want string) {
		t.Helper()
		r := admin.cancel(removing.ID)
		if r.exitCode != exitConflict {
			t.Errorf("%s, operation cancel exited with %d, want %d", when, r.exitCode, exitConflict)
		}
		if !strings.Contains(r.stderr, want) {
			t.Errorf("%s, operation cancel printed %q, want it to say %q", when, r.stderr, want)
		}
	}

	check("while it goes on", "removing a project stops its apps at once")
	web.goesOn()
	waitUntil(t, "the removal ends", func() bool { return admin.operation(removing.ID).EndedAt != "" })
	check("after it ended", "it ended already, and its result is succeeded")
	var denied []string
	for _, e := range admin.auditLog()[start:] {
		if e.Action == "cancel-operation" {
			denied = append(denied, e.Target+" "+e.Result)
		}
	}
	if want := []string{"blog denied", "blog denied"}; !slices.Equal(denied, want) {
		t.Errorf("the audit log says %q of the cancellations, want %q", denied, want)
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}

func TestRemovalIsRepeatedAfterTheProjectIsGone(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	request, bearer := admin.removesProject(), "Bearer "+s.token()
	first := newTool(t, s).changeWithKey(request, bearer)
	admin.waitForEndOf(first)

	if again := newTool(t, s).changeWithKey(request, bearer); again != first {
		t.Errorf("without the project, the server answered\n%s\nwant\n%s", again, first)
	}
	admin.createProject("blog")
	if again := newTool(t, s).changeWithKey(request, bearer); again != first {
		t.Errorf("with a new project of the same name, the server answered\n%s\nwant\n%s", again, first)
	}
	if left := admin.projects(); len(left) != 1 {
		t.Errorf("the server has the projects %+v, want the new one", left)
	}
}

func TestRequestIsRepeatedWhileItsProjectIsBeingRemoved(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	create, bearer := change{"POST", "/api/v1/projects/blog/apps", `{"name":"db","document":{"image":"nginx","volumes":[{"name":"data","folder":"/data"}]}}`}, "Bearer "+s.token()
	first := newTool(t, s).changeWithKey(create, bearer)
	admin.waitForEndOf(first)
	web.deletesVolumesWith(waitsToGoOn)
	removing := readJSON[appOperation](admin, "project", "remove", "blog", "--yes", "--delete-volumes", "--no-wait")
	admin.waitForPart(removing.ID, "web", "deleting")

	if again := newTool(t, s).changeWithKey(create, bearer); again != first {
		t.Errorf("the server answered\n%s\nwant\n%s", again, first)
	}
	web.goesOn()
	waitUntil(t, "the removal ends", func() bool { return admin.operation(removing.ID).EndedAt != "" })
}

func TestRemovalThatFailedGoesOnWithWhatIsLeft(t *testing.T) {
	t.Parallel()
	admin, web := startServerWithFullProject(t)
	web.deletesVolumesWith(`echo "Error: the disk does not answer" >&2; exit 125`)

	r := admin.removeProject("blog", "--yes", "--delete-volumes")
	if r.exitCode != exitNotDone {
		t.Errorf("project remove exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{"the project blog was removed only in part", "on web, ", "the disk does not answer"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
	}
	if state := admin.projects()[0].State; state != "partly-removed" {
		t.Errorf("the project is %s, want partly-removed", state)
	}
	if traces := web.traces(); len(traces) != 1 { // the network goes last
		t.Errorf("the machine has %v, want only the network", traces)
	}
	admin.checkUnchangeable("project-partly-removed", "")
	admin.checkAppIsOnlyStopped()

	web.deletesVolumesWith("")
	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Errorf("the second time, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}

func TestOperationThatEndedIsTooLateToCancelWhateverItsProjectIs(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(admin, web *computer){
		"while the project is being removed": func(admin, web *computer) {
			web.deletesVolumesWith(waitsToGoOn)
			admin.waitForPart(admin.noWait("project", "remove", "blog", "--yes", "--delete-volumes"), "web", "deleting")
		},
		"once the project was removed in part": func(admin, web *computer) {
			web.deletesVolumesWith("exit 125")
			if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != exitNotDone {
				admin.t.Fatalf("project remove exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, web := startServerWithFullProject(t)
			ended := readJSON[appOperation](admin, "app", "restart", "blog/web")
			remove(admin, web)

			r := admin.cancel(ended.ID, "--json")
			if r.exitCode != exitConflict {
				t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitConflict)
			}
			checkFailureSays(t, r, "too-late-to-cancel", "it ended already, and its result is succeeded")
		})
	}
}

func TestRemovalSaysWhatEachMachineDoes(t *testing.T) {
	t.Parallel()
	admin, _, _ := startServerWithTwoMachines(t)
	admin.createdApp("blog/web", "--machine", "web")
	admin.createdApp("blog/db", "--machine", "db", "--volume", "data:/data")

	r := admin.removeProject("blog", "--yes", "--delete-volumes")
	said := strings.Split(strings.TrimSpace(r.stderr), "\n")
	slices.Sort(said) // the machines work at the same time
	if want := []string{"Deleting the volumes on db", "Removing the apps from db", "Removing the apps from web"}; !slices.Equal(said, want) {
		t.Errorf("project remove said %q, want %q", said, want)
	}
	id := admin.auditLog()[len(admin.auditLog())-1].Operation
	checkLines(t, admin.nori("", "operation", "show", id).stdout,
		`^ID: +`+id+`$`, `^Action: +remove-project$`, `^Project: +blog$`, `^Machine: +db \(succeeded\), web \(succeeded\)$`, `^Result: +succeeded$`, `^Reason: +-$`,
		`^Steps: +stopping on db, deleting on db, stopping on web$`, `^Began: `, `^Ended: `, `^Log: +-$`)
}

func TestRemovingAProjectNeedsAdminOverTheInstallation(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	for name, client := range map[string]*computer{ //nolint:paralleltest // the cases share a server
		"admin over the project":        signedInWith(t, admin.createProjectToken("over-blog", "admin", "blog"), s),
		"operate over the installation": signedInWith(t, admin.createToken("operator", "operate"), s),
	} {
		t.Run(name, func(t *testing.T) {
			start := len(admin.in(t).auditLog())
			r := client.in(t).removeProject("blog", "--yes", "--json")
			if r.exitCode != exitDenied {
				t.Errorf("project remove exited with %d, want %d", r.exitCode, exitDenied)
			}
			denied := admin.in(t).auditLog()[start:]
			if len(denied) != 1 {
				t.Fatalf("the audit log has %+v, want one entry", denied)
			}
			if got := denied[0].Action; got != "remove-project" {
				t.Errorf("the audit log has the action %q, want remove-project", got)
			}
			if got := denied[0].Target; got != "blog" {
				t.Errorf("the audit log has the target %q, want blog", got)
			}
			if got := denied[0].Result; got != "denied" {
				t.Errorf("the audit log has the result %q, want denied", got)
			}
		})
	}
	if admin.removedAll(web) {
		t.Error("the project was removed")
	}
}

func TestRemovingAProjectLeavesTheOthers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	admin.createdApp("shop/web", "--volume", "data:/data", "--variable", "A=\uffff")
	before := append(web.traces(), web.keptVolumes()...)
	web.podmanLists([]byte(`[{"Names":["site"],"Image":"nginx","State":"running","Labels":{"nori.project":"copied"},"Networks":["podman"]}]`))
	admin.createdApp("blog/web", "--volume", "data:/data", "--variable", "A=\uffff")

	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if after := append(web.traces(), web.keptVolumes()...); !slices.Equal(after, before) {
		t.Errorf("the machine has %v, want %v", after, before)
	}
	if state := readJSON[app](admin, "app", "show", "shop/web").State; state != "running" {
		t.Errorf("the app of the other project is %s, want running", state)
	}
	for _, asked := range web.askedOfPodman() {
		if strings.HasPrefix(asked, "rm ") {
			t.Errorf("the agent asked Podman for %q, which removes a container of someone else", asked)
		}
	}
}

func TestProjectWhoseNetworkSomeoneElseUsesIsNotRemoved(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	network := "nori-project-" + readJSON[project](admin, "project", "show", "blog").ID
	before := web.traces()
	web.podmanLists([]byte(`[
		{"Names":["` + appPrefix + created.ID + `"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + created.ID + `"},"Networks":["` + network + `"]},
		{"Names":["site"],"Image":"nginx","State":"running","Networks":["podman","` + network + `"]}
	]`))

	r := admin.removeProject("blog", "--yes")
	if r.exitCode != exitNotDone {
		t.Errorf("project remove exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{"the project blog was not removed, and is as it was", "Disconnect or remove it first: the container site"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
	}
	if traces := web.traces(); !slices.Equal(traces, before) {
		t.Errorf("the machine has %v, want %v", traces, before)
	}
	if state := admin.projects()[0].State; state != "active" {
		t.Errorf("the project is %s, want active", state)
	}
	admin.changed("restart", "blog/web")
}

func TestNewProjectWithTheNameOfARemovedOneIsAnother(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	old := readJSON[project](admin, "project", "show", "blog")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	removed := admin.createdApp("blog/web", "--volume", "data:/data")
	if r := admin.nori("secret", "registry", "add", "blog", "ghcr.io", "--user", "octocat"); r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}

	created := admin.createProject("blog")
	if created.ID == old.ID {
		t.Error("the new project has the ID of the one that was removed")
	}
	if created.IDRange == old.IDRange {
		t.Error("the new project has the range of the one that was removed, although others had no project")
	}
	if listed := client.projects(); len(listed) != 0 {
		t.Errorf("the access token for the old project lists %+v", listed)
	}
	if got, want := parseFailure(t, client.nori("", "project", "show", "blog", "--json").stderr).Code, "project-not-found"; got != want {
		t.Errorf("with the access token for the old project, the code is %q, want %q", got, want)
	}
	if covered, want := client.scope(), scopeOver(); !reflect.DeepEqual(covered, want) {
		t.Errorf("the access token covers %+v, want %+v", covered, want)
	}
	if list := admin.nori("", "registry", "list", "blog").stdout; strings.Contains(list, "ghcr.io") {
		t.Errorf("the new project has the credential of the old one:\n%s", list)
	}
	second := admin.createdApp("blog/web")
	if second.ID == removed.ID {
		t.Errorf("the app of the new project has the ID %s, want another one than %s", second.ID, removed.ID)
	}
	if second.Revision.Number != 1 {
		t.Errorf("the app of the new project has the revision %d, want 1", second.Revision.Number)
	}
	o := admin.operation(removed.Revision.Operation)
	if o.AppID != removed.ID {
		t.Errorf("the operation that created the old app has the ID of the app %s, want %s", o.AppID, removed.ID)
	}
	if o.Result != "succeeded" {
		t.Errorf("the operation that created the old app has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

// Whoever loses the race is refused. Nothing of a project that was removed stays.
func TestProjectIsEitherRemovedOrChanged(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"by a new app":    {"app", "create", "blog/api", "--image", "nginx", "--volume", "data:/data", "--json"},
		"by a change":     {"app", "change", "blog/web", "--volume", "data:/data", "--json"},
		"by a credential": {"registry", "add", "blog", "ghcr.io", "--user", "octocat", "--json"},
		"by a secret":     {"secret", "create", "blog/PASSWORD", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web")
			removing := start(t, admin.command(context.Background(), "project", "remove", "blog", "--yes", "--json"))
			change := admin.command(context.Background(), args...)
			change.Stdin = strings.NewReader("secret")
			changing := start(t, change)
			removed, changed := removing.exitCode() == 0, changing.exitCode() == 0

			if !removed && !changed {
				t.Errorf("both were refused:\n%s\n%s", removing.stderr.String(), changing.stderr.String())
			}
			if admin.removedAll(web) != removed {
				t.Errorf("project remove exited with 0: %t, and the project does not say so", removed)
			}
			if refused := removing.stderr.String(); !removed && !regexp.MustCompile(`"code":"(revision-changed|operation-running|volumes-not-confirmed)"`).MatchString(refused) {
				t.Errorf("removing was refused with %s", refused)
			}
			if refused := changing.stderr.String(); !changed && !regexp.MustCompile(`"code":"(project-not-found|operation-running)"`).MatchString(refused) {
				t.Errorf("the change was refused with %s", refused)
			}
		})
	}
}

func TestImagesThatOnlyARemovedProjectNeedsAreDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	admin.createProject("shop")
	admin.createdApp("shop/web") // with the version that the tag has now
	web.waitForImages(version1, version2)

	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	web.waitForImages(version2)
}

func TestProjectWhoseAppHasDriftIsRemoved(t *testing.T) {
	t.Parallel()
	for name, happens := range driftOfApp {
		t.Run("after "+name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			happens(web, admin.createdApp("blog/web", "--variable", "LEVEL=info").ID)

			if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
				t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
			}
			if !admin.removedAll(web) {
				t.Error("the project was not removed")
			}
			if left, err := filepath.Glob(filepath.Join(web.systemd().units(), appPrefix+"*")); err != nil {
				t.Fatal(err)
			} else if len(left) != 0 {
				t.Errorf("systemd still has %v, want nothing of the app", left)
			}
		})
	}
}

// Each kind of thing that a project can have leaves something else on the machine.
func TestProjectWithAJobAndOldRevisionsIsRemoved(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(web *computer, job, app string){
		"as Nori recorded it":              func(*computer, string, string) {},
		"while systemd runs the job":       func(web *computer, job, _ string) { web.holdsJobs(); web.asksSystemd("start", job) },
		"after someone deleted both units": func(web *computer, job, app string) { web.deletesUnit(job); web.deletesUnit(app) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/OLD", secretValue)
			admin.createSecret("blog/NEW", "another "+secretValue)
			old := []string{"-e", "A=" + asSecret("OLD"), "--volume", "data:/data", "--file", admin.personFile("a.conf", "a", 0o600) + ":/a.conf"}
			job := admin.createdApp("blog/migrate", append(old, "--job", "--add-capability", "NET_ADMIN")...)
			site := admin.createdApp("blog/web", append(old, "--depends-on", "migrate=ended-well")...)
			admin.changed("change", "blog/migrate", "-e", "A="+asSecret("NEW"), "--run")
			admin.changed("change", "blog/web", "-e", "A="+asSecret("NEW"))
			admin.changed("go-back", "blog/web", "1")
			happens(web, job.ID, site.ID)

			if r := admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
				t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
			}
			if !admin.removedAll(web) {
				t.Error("the project was not removed")
			}
			for name, id := range map[string]string{"job": job.ID, "app": site.ID} {
				if state := web.systemd().appState(appPrefix + id).Active; state == "active" {
					t.Errorf("the %s still runs", name)
				}
			}
		})
	}
}

// A job has no time limit, so whoever wants the project gone has to stop it first.
func TestProjectIsNotRemovedWhileItsJobRuns(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/migrate", "--job")
	web.holdsJobs()
	running := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(running.ID, "running")

	refused := parseFailure(t, admin.removeProject("blog", "--yes", "--json").stderr)
	if refused.Code != "operation-running" {
		t.Errorf("the code is %q, want operation-running", refused.Code)
	}
	if refused.Operation != running.ID {
		t.Errorf("the operation is %q, want %q", refused.Operation, running.ID)
	}
	if state := admin.jobNow().State; state != "running" {
		t.Errorf("the job is %s, want running", state)
	}

	admin.changed("stop", "blog/migrate")
	if r := admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Errorf("after the job was stopped, project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if !admin.removedAll(web) {
		t.Error("the project was not removed")
	}
}
