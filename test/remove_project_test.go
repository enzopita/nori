package test

import (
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

func TestRemovedProjectLeavesNothing(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createdApp("blog/web", "--machine", "web", "--variable", "A=\uffff") // which needs a secret of Podman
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
	if len(entries) == 0 || entries[0].Operation == "" {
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
	if len(entries) == 0 || entries[0].Operation == "" {
		t.Fatalf("the audit log has %+v, want the operation", entries)
	}
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Operation: entries[0].Operation, Result: "succeeded"},
	})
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

	term := admin.openTerminal("project", "remove", "blog")
	term.waitFor("[y/N] ")
	checkLines(t, strings.ReplaceAll(term.screen.String(), "\r", ""),
		`^This removes the project blog `, `^  Machines: +db, web$`, `^  Apps: +db on db, web on web$`, `^  Volumes: +data on db$`,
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

func TestRemovingAProjectNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for _, args := range [][]string{{"blog", "--json"}, {"blog", "--delete-volumes", "--json"}} {
		r := admin.nori("yes\n", append([]string{"project", "remove"}, args...)...)
		if got, want := parseFailure(t, r.stderr).Code, "confirmation-needed"; got != want {
			t.Errorf("project remove %v: the code is %q, want %q", args, got, want)
		}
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
