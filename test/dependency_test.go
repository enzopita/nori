package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// dependency is what nori says about an app that another one waits for.
type dependency struct {
	App   string `json:"app"`
	Until string `json:"until"`
}

// waitForResult waits until an operation has a result.
func (c *computer) waitForResult(id, result string) {
	c.t.Helper()
	waitUntil(c.t, "the operation "+result, func() bool { return c.operation(id).Result == result })
}

func TestAppSaysWhichOnesMustBeReadyFirst(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	db := admin.createdApp("blog/db", "--health-cmd", "ready")
	cache := admin.createdApp("blog/cache")

	r := admin.createApp("blog/api", "--image", "nginx:1.29", "--depends-on", "db=healthy", "--depends-on", "cache")
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	created := readJSON[app](admin, "app", "show", "blog/api")
	if want := []dependency{{"db", "healthy"}, {"cache", "started"}}; !slices.Equal(created.Document.Dependencies, want) {
		t.Errorf("the app depends on %+v, want %+v", created.Document.Dependencies, want)
	}
	if text, want := admin.nori("", "app", "show", "blog/api").stdout, "Depends on: db (healthy), cache (started)\n"; !strings.Contains(text, want) {
		t.Errorf("app show printed %q, want it to say %q", text, want)
	}
	// systemd keeps the order when the machine starts, and starts none because of another.
	unit := web.unitOfApp(created.ID)
	checkUnitHas(t, unit, "After="+appPrefix+db.ID+".service", "After="+appPrefix+cache.ID+".service")
	for _, starts := range []string{"Wants=" + appPrefix, "Requires=", "BindsTo=", "PartOf="} {
		if strings.Contains(unit, starts) {
			t.Errorf("the unit is\n%s\nwant it without %s", unit, starts)
		}
	}
}

func TestChangeOfTheAppsThatAnotherOneWaitsFor(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	db := admin.createdApp("blog/db", "--health-cmd", "ready")
	cache := admin.createdApp("blog/cache")
	created := admin.createdApp("blog/web", "--depends-on", "db", "--depends-on", "cache")

	admin.changed("change", "blog/web", "--depends-on", "db=healthy", "--remove-dependency", "cache")
	if got, want := admin.appNow().Document.Dependencies, []dependency{{"db", "healthy"}}; !slices.Equal(got, want) {
		t.Errorf("the app depends on %+v, want %+v", got, want)
	}
	unit := web.unitOfApp(created.ID)
	checkUnitHas(t, unit, "After="+appPrefix+db.ID+".service")
	if strings.Contains(unit, cache.ID) {
		t.Errorf("the unit is\n%s\nwant it without %s, on which the app does not depend anymore", unit, cache.ID)
	}
	r := admin.change("change", "blog/web", "--remove-dependency", "cache", "--json")
	refused := parseFailure(t, r.stderr)
	if refused.Code != "invalid-command" {
		t.Errorf("removing a dependency that is not there printed the code %q, want invalid-command", refused.Code)
	}
	if want := "--remove-dependency names a dependency that the app does not have"; !strings.Contains(refused.Error, want) {
		t.Errorf("removing a dependency that is not there printed the error %q, want it to say %q", refused.Error, want)
	}
}

func TestDependencyThatCannotBeIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	newMachine(t, "5.4.2").join(admin, "other")
	admin.createProject("shop")
	create := func(name string, args ...string) []string {
		return append([]string{"app", "create", name, "--image", "nginx:1.29"}, args...)
	}
	for _, args := range [][]string{
		create("blog/db", "--machine", "web", "--health-cmd", "ready"),
		create("blog/plain", "--machine", "web"),
		create("blog/unchecked", "--machine", "web", "--no-healthcheck"),
		create("blog/api", "--machine", "web", "--depends-on", "db=healthy"),
		create("blog/front", "--machine", "web", "--depends-on", "api"),
		create("blog/far", "--machine", "other"),
		create("shop/till", "--machine", "web"),
	} {
		if r := admin.operate(args...); r.exitCode != 0 {
			t.Fatalf("%v exited with %d: %s", args, r.exitCode, r.stderr)
		}
	}
	before, start := admin.apps(), web.downloads()

	const first = "(body.document.dependencies[0].app)"
	for name, test := range map[string]struct { //nolint:paralleltest // the cases share a server
		args   []string
		reason string
	}{
		"on itself, when it is created": {create("blog/web", "--machine", "web", "--depends-on", "web"), "an app cannot depend on itself " + first},
		"on itself, when it is changed": {[]string{"app", "change", "blog/db", "--depends-on", "db"}, "an app cannot depend on itself " + first},
		"in a circle of two":            {[]string{"app", "change", "blog/db", "--depends-on", "api"}, "these apps would wait for each other: api, db, api (body.document.dependencies)"},
		"in a circle of three":          {[]string{"app", "change", "blog/db", "--depends-on", "front"}, "these apps would wait for each other: api, db, front, api (body.document.dependencies)"},
		"on an app of another machine": {
			create("blog/web", "--machine", "web", "--depends-on", "db", "--depends-on", "far"),
			"the app is on the machine other, and an app can only wait for the ones of its own machine (body.document.dependencies[1].app)",
		},
		"on an app that does not exist":    {create("blog/web", "--machine", "web", "--depends-on", "ghost"), "the project has no app with this name " + first},
		"on an app of another project":     {create("blog/web", "--machine", "web", "--depends-on", "till"), "the project has no app with this name " + first},
		"on the health of a plain app":     {create("blog/web", "--machine", "web", "--depends-on", "plain=healthy"), "the app has no health check"},
		"on a health that nobody checks":   {create("blog/web", "--machine", "web", "--depends-on", "unchecked=healthy"), "the app has no health check"},
		"until something that nobody does": {create("blog/web", "--machine", "web", "--depends-on", "db=happy"), "body.document.dependencies[0].until"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.operate(append(test.args, "--json")...)
			refused := parseFailure(t, r.stderr)
			if refused.Code != "invalid-request" {
				t.Errorf("the code is %q, want invalid-request", refused.Code)
			}
			if !strings.Contains(refused.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.reason)
			}
			for _, given := range []string{"ghost", "happy"} {
				if strings.Contains(refused.Error, given) {
					t.Errorf("printed %q, which has the value %q that was given", refused.Error, given)
				}
			}
		})
	}
	if after := admin.apps(); !slices.EqualFunc(before, after, func(a, b app) bool { return a.ID == b.ID && *a.Revision == *b.Revision }) {
		t.Errorf("the apps are %+v, want still %+v", after, before)
	}
	if got := web.downloads(); got != start {
		t.Errorf("the machine downloaded %d images more, want none", got-start)
	}
}

func TestAppKeepsTheHealthCheckThatAnotherOneWaitsFor(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createdApp("blog/db", "--health-cmd", "ready")
	admin.createdApp("blog/api", "--depends-on", "db=healthy")
	for name, args := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"without any check":              {"--no-healthcheck"},
		"with only the one of its image": {"--health-cmd", ""},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			refused := parseFailure(t, admin.change("change", "blog/db", append(args, "--json")...).stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if want := "the app api waits until this one is healthy, so it needs a health check"; !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say %q", refused.Error, want)
			}
		})
	}
	admin.changed("change", "blog/api", "--depends-on", "db=started")
	admin.changed("change", "blog/db", "--no-healthcheck")
}

func TestHealthCheckOfAnImageCountsForTheAppsThatWait(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasImagesWithACheck()
	web.checksAppsWith("true")
	admin.createdApp("blog/db")
	admin.createdApp("blog/api", "--depends-on", "db=healthy")
}

// The server never heard how the creation ended, so it learns what the image has from the
// next operation that gives the app its image.
func TestHealthCheckOfAnImageIsKnownOnceTheAppIsAppliedAgain(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.abandonsCreation()
	i.admin.changed("apply", "blog/web")

	refused := parseFailure(t, i.admin.createApp("blog/api", "--image", "nginx:1.29", "--depends-on", "web=healthy", "--json").stderr)
	if refused.Code != "invalid-request" {
		t.Errorf("the refusal has the code %q, want invalid-request", refused.Code)
	}
	if want := "the app has no health check"; !strings.Contains(refused.Error, want) {
		t.Errorf("the refusal has the error %q, want it to say %q", refused.Error, want)
	}
}

func TestCommandNamesEachDependencyOnce(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/db")
	for name, args := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"twice":        {"--depends-on", "db", "--depends-on", "db=healthy"},
		"without name": {"--depends-on", "=healthy"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.createApp(append([]string{"blog/web", "--image", "nginx:1.29", "--json"}, args...)...)
			if refused := parseFailure(t, r.stderr); refused.Code != "invalid-command" {
				t.Errorf("the code is %q, want invalid-command", refused.Code)
			}
		})
	}
}

func TestAppThatOthersDependOnIsNotRemoved(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	db := admin.createdApp("blog/db")
	admin.createdApp("blog/web", "--depends-on", "db")
	release := web.holdsDownloads()
	api := readJSON[appOperation](admin, "app", "create", "blog/api", "--image", "nginx:1.29", "--depends-on", "db", "--no-wait")

	// The one that is still being created counts too.
	r := admin.change("remove", "blog/db", "--json")
	if want := 8; r.exitCode != want {
		t.Errorf("app remove exited with %d, want %d", r.exitCode, want)
	}
	refused := parseFailure(t, r.stderr)
	if want := "in-use"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "these apps depend on the app, and nothing changed: api, web"; refused.Error != want {
		t.Errorf("printed %q, want %q", refused.Error, want)
	}
	if state := readJSON[app](admin, "app", "show", "blog/db").State; state != "running" {
		t.Errorf("the app is %s, want it to run", state)
	}
	if unit := web.unitOfApp(db.ID); unit == "" {
		t.Error("the unit of the app is empty, want it as it was")
	}

	release()
	admin.waitForResult(api.ID, "succeeded")
	admin.changed("remove", "blog/api")
	admin.changed("change", "blog/web", "--remove-dependency", "db")
	admin.changed("remove", "blog/db")
}

func TestNoAppDependsOnOneThatIsBeingRemoved(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/db")
	release := web.makesSystemd("reloads-held")
	removal := readJSON[appOperation](admin, "app", "remove", "blog/db", "--yes", "--no-wait")

	refused := parseFailure(t, admin.createApp("blog/web", "--image", "nginx:1.29", "--depends-on", "db", "--json").stderr)
	if want := "operation-running"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if refused.Operation != removal.ID {
		t.Errorf("the operation is %q, want %q", refused.Operation, removal.ID)
	}
	if want := "the app db has another operation that did not end yet, and nothing changed"; !strings.HasPrefix(refused.Error, want) {
		t.Errorf("printed %q, want it to begin with %q", refused.Error, want)
	}
	release()
	admin.waitForResult(removal.ID, "succeeded") // or the machine would still write in the folder of the test
}

func TestTwoChangesAtTheSameTimeDoNotMakeACircle(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/api")
	admin.createdApp("blog/web")
	release := web.holdsDownloads()
	defer release()
	readJSON[appOperation](admin, "app", "change", "blog/api", "--depends-on", "web", "--no-wait")

	refused := parseFailure(t, admin.change("change", "blog/web", "--depends-on", "api", "--json").stderr)
	if want := "invalid-request"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "these apps would wait for each other: api, web, api"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
}

// Nobody would find out whether that one exists in the end, because a stopped app waits
// for nothing.
func TestStoppedAppDoesNotDependOnOneThatIsBeingCreated(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	release := web.holdsDownloads()
	creation := readJSON[appOperation](admin, "app", "create", "blog/db", "--image", "nginx:1.29", "--no-wait")

	refused := parseFailure(t, admin.change("change", "blog/web", "--depends-on", "db", "--json").stderr)
	if want := "operation-running"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if refused.Operation != creation.ID {
		t.Errorf("the operation is %q, want %q", refused.Operation, creation.ID)
	}
	release()
	admin.waitForResult(creation.ID, "succeeded")
	admin.changed("change", "blog/web", "--depends-on", "db")
}

// Only an operation that nobody knows the end of, or an import that failed, can leave an app
// like that, so the test changes the data itself.
func TestAppWhoseDependencyIsGoneCanStopDependingOnIt(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createdApp("blog/db")
	i.admin.createdApp("blog/web", "--depends-on", "db")
	i.admin.createdApp("blog/migrate", "--job", "--depends-on", "db")
	i.server.stop()
	changeData(t, i.data, `UPDATE apps SET removed_at = 100 WHERE name = 'db'`)
	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.waitForMachine("web", true)

	for _, args := range [][]string{ //nolint:paralleltest // the cases share a server
		{"start", "blog/web"},
		{"restart", "blog/web"},
		{"update-image", "blog/web"},
		{"apply", "blog/web"},
		{"run", "blog/migrate"},
		{"change", "blog/migrate", "--run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			refused := parseFailure(t, i.admin.in(t).change(args[0], args[1], append(args[2:], "--json")...).stderr)
			if want := "dependency-gone"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
		})
	}
	i.admin.changed("change", "blog/web", "--remove-dependency", "db")
	i.admin.changed("restart", "blog/web")
}

// Only the machine learns that the new image of an app has no health check.
func TestAppThatWaitsForAHealthCheckThatIsGoneSaysSo(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasImagesWithACheck()
	web.checksAppsWith("true")
	admin.createdApp("blog/db")
	admin.createdApp("blog/web", "--depends-on", "db=healthy")
	if err := os.Remove(filepath.Join(web.home, "image-has-check")); err != nil {
		t.Fatal(err)
	}
	admin.changed("change", "blog/db", "--image", "nginx:1.30")

	checkFailure(t, admin.change("restart", "blog/web", "--json"), "failed", "it waits until blog/db is healthy, and that app has no health check")
	if state := admin.appNow().State; state != "healthy" { // with the image from before
		t.Errorf("the app is %s, want still healthy", state)
	}
	admin.changed("change", "blog/web", "--depends-on", "db=started")
}
