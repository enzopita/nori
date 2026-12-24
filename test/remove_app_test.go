package test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestRemovedAppLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(admin, web *computer, created app){
		"when it was running":                              func(*computer, *computer, app) {},
		"when it was stopped":                              func(admin, _ *computer, _ app) { admin.changed("stop", "blog/web") },
		"when it was failing":                              func(_, web *computer, created app) { web.endsApp(created.ID, 3) },
		"when an agent was killed while it wrote its unit": func(_, web *computer, created app) { web.leavesUnitUnfinished(created.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "A=\uffff") // which needs a secret of Podman
			if len(web.secretsOfPodman()) == 0 {
				t.Fatal("Podman has no secret of the app")
			}
			prepare(admin, web, created)
			start := len(admin.auditLog())

			r := admin.change("remove", "blog/web")
			if r.exitCode != 0 {
				t.Fatalf("app remove exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Removed the app blog/web from web\n"; r.stdout != want {
				t.Errorf("app remove printed %q, want %q", r.stdout, want)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
			if state := web.systemd().appState(appPrefix + created.ID); state.Active != "inactive" {
				t.Errorf("the service of the app is %s, want inactive", state.Active)
			}
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if got, want := parseFailure(t, admin.nori("", "app", "show", "blog/web", "--json").stderr).Code, "app-not-found"; got != want {
				t.Errorf("the code of app show is %q, want %q", got, want)
			}
			entries := admin.auditLog()[start:]
			if len(entries) == 0 {
				t.Fatal("the audit log has nothing of the removal")
			}
			if entries[0].Operation == "" {
				t.Fatalf("the audit log has %+v, want the operation", entries)
			}
			checkEntries(t, entries, []entry{
				{User: "admin", AccessTokenName: "first", Action: "remove-app", Target: "blog/web", Operation: entries[0].Operation, Result: "accepted"},
				{User: "admin", AccessTokenName: "first", Action: "remove-app", Target: "blog/web", Operation: entries[0].Operation, Result: "succeeded"},
			})
			o := admin.operation(entries[0].Operation)
			if o.Action != "remove" {
				t.Errorf("the action is %q, want remove", o.Action)
			}
			if o.AppID != created.ID {
				t.Errorf("the ID of the app is %s, want %s", o.AppID, created.ID)
			}
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
		})
	}
}

func TestRemovingAnAppLeavesTheOthersOfItsProject(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created, other := admin.createdApp("blog/web"), admin.createdApp("blog/api")
	before := web.traces()

	admin.changed("remove", "blog/web")
	want := slices.DeleteFunc(before, func(name string) bool { return strings.Contains(name, created.ID) })
	if got := web.traces(); !slices.Equal(got, want) {
		t.Errorf("the machine has %v, want %v", got, want)
	}
	apps := admin.apps()
	if len(apps) != 1 {
		t.Fatalf("the apps are %+v, want one", apps)
	}
	if apps[0].ID != other.ID {
		t.Errorf("the app has the ID %s, want %s", apps[0].ID, other.ID)
	}
	if apps[0].State != "running" {
		t.Errorf("the app is %s, want running", apps[0].State)
	}
}

func TestNewAppTakesTheNameOfARemovedOne(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	first := admin.createdApp("blog/web")
	admin.changed("remove", "blog/web")

	second := admin.createdApp("blog/web")
	if second.ID == first.ID {
		t.Errorf("both apps have the ID %s", second.ID)
	}
	if second.Revision == nil {
		t.Fatal("there is no revision")
	}
	if second.Revision.Number != 1 {
		t.Errorf("the revision is %d, want 1", second.Revision.Number)
	}
	if second.Revision.Operation == first.Revision.Operation {
		t.Errorf("the operation of the revision is %q, want another one than %q", second.Revision.Operation, first.Revision.Operation)
	}
	if apps := admin.apps(); len(apps) != 1 {
		t.Fatalf("the apps are %+v, want one", apps)
	} else if apps[0].ID != second.ID {
		t.Errorf("the app is %+v, want the new one, %s", apps[0], second.ID)
	}
}

func TestRemovingAsksInATerminal(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		keys    string
		removes bool
	}{
		"and takes yes":     {"yes\n", true},
		"and takes no":      {"no\n", false},
		"and takes nothing": {"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			before := web.traces()

			term := admin.openTerminal("app", "remove", "blog/web")
			term.waitFor("[y/N] ")
			for _, want := range []string{"the app blog/web from web", "nginx:1.29", "running", created.ID} {
				if screen := term.screen.String(); !strings.Contains(screen, want) {
					t.Errorf("the terminal asks without %q:\n%s", want, screen)
				}
			}
			term.typeKeys(test.keys)
			if code := term.exitCode(); (code == 0) != test.removes {
				t.Errorf("app remove exited with %d:\n%s", code, term.screen.String())
			}
			if removed := len(admin.apps()) == 0; removed != test.removes {
				t.Errorf("removed the app: %t, want %t", removed, test.removes)
			}
			if !test.removes && !slices.Equal(web.traces(), before) {
				t.Errorf("the machine has %v, want %v", web.traces(), before)
			}
		})
	}
}

func TestRemovingNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	start := len(admin.auditLog())

	r := admin.nori("yes\n", "app", "remove", "blog/web", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("app remove exited with %d, want %d", r.exitCode, exitFailure)
	}
	refused := parseFailure(t, r.stderr)
	if want := "confirmation-needed"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if !strings.Contains(refused.Error, "--yes") {
		t.Errorf("printed %q, want it to say how to go on", refused.Error)
	}
	if state := admin.appNow().State; state != "running" {
		t.Errorf("the app is %s, want running", state)
	}
	checkEntries(t, admin.auditLog()[start:], nil)
}

func TestRemovingAsksAgainWhenTheNameIsOfAnotherApp(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	term := admin.openTerminal("app", "remove", "blog/web")
	term.waitFor("[y/N] ")
	admin.changed("remove", "blog/web")
	second := admin.createdApp("blog/web")

	term.typeKeys("yes\n")
	asks := regexp.MustCompile(`(?s)\[y/N\] .*Nothing was removed.*` + second.ID + `.*\[y/N\] `)
	waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
	now := admin.appNow()
	if now.ID != second.ID {
		t.Errorf("the app has the ID %s, want %s", now.ID, second.ID)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	term.typeKeys("yes\n")
	if code := term.exitCode(); code != 0 {
		t.Errorf("app remove exited with %d:\n%s", code, term.screen.String())
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestRemovingAsksAgainWhenTheAppChanged(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	term := admin.openTerminal("app", "remove", "blog/web")
	term.waitFor("[y/N] ")
	admin.changed("change", "blog/web", "--image", "nginx:1.30")

	term.typeKeys("yes\n")
	asks := regexp.MustCompile(`(?s)\[y/N\] .*Nothing was removed: meanwhile, someone changed the app.*nginx:1\.30.*\[y/N\] `)
	waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
	now := admin.appNow()
	if now.ID != created.ID {
		t.Errorf("the app has the ID %s, want %s", now.ID, created.ID)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	term.typeKeys("no\n")
	if code := term.exitCode(); code == 0 {
		t.Errorf("app remove exited with 0:\n%s", term.screen.String())
	}
	if apps := admin.apps(); len(apps) != 1 {
		t.Errorf("the server has the apps %+v, want the one that nobody confirmed", apps)
	}
}

func TestServerRemovesOnlyTheRevisionThatWasConfirmed(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--image", "nginx:1.30")

	refused := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/apps/web?id="+created.ID+"&revision=1", "Bearer "+s.token(), nil)
	var answered struct {
		Code    string `json:"code"`
		Current struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		} `json:"current"`
	}
	if err := json.Unmarshal([]byte(readAll(t, refused)), &answered); err != nil {
		t.Fatal(err)
	}
	if answered.Code != "revision-changed" {
		t.Errorf("the code is %q, want revision-changed", answered.Code)
	}
	if answered.Current.ID != created.ID {
		t.Errorf("the current revision has the ID %s, want %s", answered.Current.ID, created.ID)
	}
	if answered.Current.Revision != 2 {
		t.Errorf("the current revision is %d, want 2", answered.Current.Revision)
	}
	if now := admin.appNow(); now.State != "running" {
		t.Errorf("the app is %+v, want it running", now)
	}

	accepted := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/apps/web?id="+created.ID+"&revision=2", "Bearer "+s.token(), nil)
	if accepted.StatusCode != http.StatusAccepted {
		t.Errorf("with the current revision, the server answered %s: %s", accepted.Status, readAll(t, accepted))
	}
}

func TestServerRemovesOnlyTheAppThatWasConfirmed(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	first := admin.createdApp("blog/web")
	admin.changed("remove", "blog/web")
	second := admin.createdApp("blog/web")
	start := len(admin.auditLog())

	response := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/apps/web?revision=1&id="+first.ID, "Bearer "+s.token(), nil)
	if response.StatusCode != http.StatusConflict {
		t.Errorf("the server answered %s, want %d", response.Status, http.StatusConflict)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	unconfirmed := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/apps/web", "Bearer "+s.token(), nil)
	refused := parseFailure(t, readAll(t, unconfirmed))
	if want := "invalid-request"; refused.Code != want {
		t.Errorf("without the ID, the code is %q, want %q", refused.Code, want)
	}
	if got, want := locationsOf(refused), []string{"query.id", "query.revision"}; !slices.Equal(got, want) {
		t.Errorf("without the ID and the revision, it blames %q, want %q", got, want)
	}
	now := admin.appNow()
	if now.ID != second.ID {
		t.Errorf("the app has the ID %s, want %s", now.ID, second.ID)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-app", Target: "blog/web", Result: "denied"},
	})
}

func TestRemovingAnAppLeavesTheContainersOfOthers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	// Labels can be copied, and a name can be taken while the app is stopped. Only both
	// together are of Nori.
	web.podmanLists([]byte(`[
		{"Names":["` + appPrefix + created.ID + `"],"Image":"nginx","State":"running","Labels":null},
		{"Names":["copy"],"Image":"nginx","State":"running","Labels":{"nori.app":"` + created.ID + `"}}
	]`))

	admin.changed("remove", "blog/web")
	for _, asked := range web.askedOfPodman() {
		if strings.HasPrefix(asked, "rm ") {
			t.Errorf("the agent asked Podman for %q, which removes a container of someone else", asked)
		}
	}
	if traces := web.traces(); len(traces) != 0 {
		t.Errorf("the machine has %v, want nothing", traces)
	}
}

func TestRemovingAnAppRemovesAContainerThatWasLeftBehind(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	name := appPrefix + created.ID
	web.podmanLists([]byte(`[{"Names":["` + name + `"],"Image":"nginx","State":"exited","Labels":{"nori.app":"` + created.ID + `"}}]`))

	admin.changed("remove", "blog/web")
	if want := "rm --force --ignore --volumes " + name; !slices.Contains(web.askedOfPodman(), want) {
		t.Errorf("the agent asked Podman for %q, want also %q", web.askedOfPodman(), want)
	}
}
