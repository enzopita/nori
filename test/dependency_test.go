package test

import (
	"slices"
	"strings"
	"testing"
)

// dependency is what nori says about an app that another one waits for.
type dependency struct {
	App   string `json:"app"`
	Until string `json:"until"`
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
	if refused := parseFailure(t, r.stderr); refused.Code != "invalid-command" || !strings.Contains(refused.Error, `the app does not depend on "cache"`) {
		t.Errorf("removing a dependency that is not there printed %q", r.stderr)
	}
}

func TestDependencyThatCannotBeIsRefused(t *testing.T) {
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
	for name, test := range map[string]struct {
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
		r := admin.operate(append(test.args, "--json")...)
		refused := parseFailure(t, r.stderr)
		if refused.Code != "invalid-request" {
			t.Errorf("%s: the code is %q, want invalid-request", name, refused.Code)
		}
		if !strings.Contains(refused.Error, test.reason) {
			t.Errorf("%s: printed %q, want it to say %q", name, refused.Error, test.reason)
		}
		if strings.Contains(refused.Error, "ghost") || strings.Contains(refused.Error, "happy") {
			t.Errorf("%s: printed %q, which has the value that was given", name, refused.Error)
		}
	}
	if after := admin.apps(); !slices.EqualFunc(before, after, func(a, b app) bool { return a.ID == b.ID && *a.Revision == *b.Revision }) {
		t.Errorf("the apps are %+v, want still %+v", after, before)
	}
	if got := web.downloads(); got != start {
		t.Errorf("the machine downloaded %d images more, want none", got-start)
	}
}

func TestAppKeepsTheHealthCheckThatAnotherOneWaitsFor(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createdApp("blog/db", "--health-cmd", "ready")
	admin.createdApp("blog/api", "--depends-on", "db=healthy")
	for name, args := range map[string][]string{
		"without any check":              {"--no-healthcheck"},
		"with only the one of its image": {"--health-cmd", ""},
	} {
		refused := parseFailure(t, admin.change("change", "blog/db", append(args, "--json")...).stderr)
		if want := "invalid-request"; refused.Code != want {
			t.Errorf("%s: the code is %q, want %q", name, refused.Code, want)
		}
		if want := "the app api waits until this one is healthy, so it needs a health check"; !strings.Contains(refused.Error, want) {
			t.Errorf("%s: printed %q, want it to say %q", name, refused.Error, want)
		}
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

func TestCommandNamesEachDependencyOnce(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/db")
	for name, args := range map[string][]string{
		"twice":        {"--depends-on", "db", "--depends-on", "db=healthy"},
		"without name": {"--depends-on", "=healthy"},
	} {
		r := admin.createApp(append([]string{"blog/web", "--image", "nginx:1.29", "--json"}, args...)...)
		if refused := parseFailure(t, r.stderr); refused.Code != "invalid-command" {
			t.Errorf("%s: the code is %q, want invalid-command", name, refused.Code)
		}
	}
}
