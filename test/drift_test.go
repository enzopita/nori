package test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// difference is one way in which an app is not as Nori recorded it.
type difference struct {
	Kind    string   `json:"kind"`
	File    string   `json:"file"`
	Options []string `json:"options"`
}

// kindsOf returns the kinds of some differences, in order.
func kindsOf(drift []difference) []string {
	kinds := make([]string, 0, len(drift))
	for _, d := range drift {
		kinds = append(kinds, d.Kind)
	}
	return kinds
}

// unitPath returns where the machine keeps the unit of an app.
func (c *computer) unitPath(id string) string {
	return filepath.Join(c.systemd().quadlets(), appPrefix+id+".container")
}

// editsUnit changes a text in the unit of an app, as a person does with an editor and
// then with systemctl daemon-reload. The app goes on as it was.
func (c *computer) editsUnit(id, from, to string) {
	c.t.Helper()
	before := c.unitOfApp(id)
	if !strings.Contains(before, from) {
		c.t.Fatalf("the unit of the app has no %q:\n%s", from, before)
	}
	c.writesUnit(id, strings.Replace(before, from, to, 1))
}

// writesUnit gives an app a unit, as a person would.
func (c *computer) writesUnit(id, content string) {
	c.t.Helper()
	c.writes(c.unitPath(id), content)
	c.reloads()
}

// writes gives the machine a file, with its folder.
func (c *computer) writes(path, content string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// deletesUnit deletes the unit of an app, as a person would.
func (c *computer) deletesUnit(id string) {
	c.t.Helper()
	if err := os.Remove(c.unitPath(id)); err != nil {
		c.t.Fatal(err)
	}
	c.reloads()
}

func (c *computer) reloads() {
	c.t.Helper()
	if err := c.systemd().reload(); err != nil {
		c.t.Fatal(err)
	}
}

func TestUnitThatSomeoneChangedIsDrift(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(web *computer, id string)
		want   func(web *computer, id string) difference
	}{
		"another value": {
			func(web *computer, id string) { web.editsUnit(id, "RestartSec=1", "RestartSec=9") },
			func(web *computer, id string) difference {
				return difference{"unit-changed", web.unitPath(id), []string{"RestartSec"}}
			},
		},
		"another value of a variable": {
			func(web *computer, id string) { web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2") },
			func(web *computer, id string) difference {
				return difference{"unit-changed", web.unitPath(id), []string{"Environment LEVEL"}}
			},
		},
		"a new line and one that is gone": {
			func(web *computer, id string) {
				web.editsUnit(id, "NoNewPrivileges=true\n", "Volume=/srv:/data\n")
			},
			func(web *computer, id string) difference {
				return difference{"unit-changed", web.unitPath(id), []string{"NoNewPrivileges", "Volume"}}
			},
		},
		"that it starts with the machine": {
			func(web *computer, id string) { web.editsUnit(id, "\n[Install]\nWantedBy=default.target\n", "") },
			func(web *computer, id string) difference {
				return difference{"unit-changed", web.unitPath(id), []string{"WantedBy"}}
			},
		},
		"only a comment": {
			func(web *computer, id string) { web.editsUnit(id, "# Written by nori", "# Changed by me, not by nori") },
			func(web *computer, id string) difference {
				return difference{"unit-changed", web.unitPath(id), nil}
			},
		},
		"the whole file is gone": {
			(*computer).deletesUnit,
			func(web *computer, id string) difference {
				return difference{"unit-missing", web.unitPath(id), nil}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
			if len(created.Drift) != 0 {
				t.Fatalf("the new app has the drift %+v, want none", created.Drift)
			}
			test.change(web, created.ID)

			now, want := admin.appNow(), test.want(web, created.ID)
			if len(now.Drift) != 1 {
				t.Fatalf("the app has the drift %+v, want only %+v", now.Drift, want)
			}
			if got := now.Drift[0]; got.Kind != want.Kind || got.File != want.File || !slices.Equal(got.Options, want.Options) {
				t.Errorf("the drift is %+v, want %+v", got, want)
			}
			if now.State != "running" {
				t.Errorf("the app is %s, want running as before", now.State)
			}
		})
	}
}

func TestDriftIsBesideTheState(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
	admin.createdApp("blog/other")
	web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")

	list := admin.nori("", "app", "list").stdout
	if want := "running, with drift"; strings.Count(list, want) != 1 {
		t.Errorf("app list printed %q, want one app that is %q", list, want)
	}
	shown := admin.nori("", "app", "show", "blog/web").stdout
	for _, want := range []string{"State:    running, with drift\n", web.unitPath(created.ID), "Environment LEVEL", "nori app apply blog/web"} {
		if !strings.Contains(shown, want) {
			t.Errorf("app show printed %q, want it to have %q", shown, want)
		}
	}
	if strings.Contains(shown, "hunter2") {
		t.Errorf("app show printed %q, with the value that someone wrote in the unit", shown)
	}
	for i, a := range admin.apps() {
		if got, want := len(a.Drift) > 0, a.Name == "web"; got != want {
			t.Errorf("that the app %d of the list (%s) has drift is %t, want %t", i, a.Name, got, want)
		}
	}
}

// asksSystemd asks something of the systemd of the person about an app, as systemctl
// does.
func (c *computer) asksSystemd(command, id string) {
	c.t.Helper()
	if err := c.systemd().runForApp(command, appPrefix+id); err != nil {
		c.t.Fatal(err)
	}
}

func TestAppThatSystemdStoppedOrStartedIsDrift(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before      func(admin *computer)
		command     string
		kind, state string
	}{
		"stopped": {func(*computer) {}, "stop", "stopped", "stopped"},
		"started": {func(admin *computer) { admin.changed("stop", "blog/web") }, "start", "started", "running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			test.before(admin)
			if drift := admin.appNow().Drift; len(drift) != 0 {
				t.Fatalf("before that, the app has the drift %+v, want none", drift)
			}
			web.asksSystemd(test.command, created.ID)

			now := admin.appNow()
			if got, want := kindsOf(now.Drift), []string{test.kind}; !slices.Equal(got, want) {
				t.Errorf("the app has the drift %v, want %v", got, want)
			}
			if now.State != test.state {
				t.Errorf("the app is %s, want %s", now.State, test.state)
			}
			if list := admin.nori("", "app", "list").stdout; !strings.Contains(list, test.state+", with drift") {
				t.Errorf("app list printed %q, want the app to be %s, with drift", list, test.state)
			}
		})
	}
}

// What systemd does by itself, and what an operation left, are not drift.
func TestAppThatNobodyChangedHasNoDrift(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens func(admin, web *computer, created app)
		state   string
	}{
		"while it runs": {func(_, _ *computer, _ app) {}, "running"},
		// systemd sees that the container ended, and starts another one.
		"after podman stop":              {func(_, web *computer, a app) { web.endsApp(a.ID, 1) }, "restarting"},
		"once it runs after podman stop": {func(_, web *computer, a app) { web.startsAppAgain(a.ID, 0) }, "running"},
		"after nori stopped it":          {func(admin, _ *computer, _ app) { admin.changed("stop", "blog/web") }, "stopped"},
		"after nori started it again": {func(admin, _ *computer, _ app) {
			admin.changed("stop", "blog/web")
			admin.changed("start", "blog/web")
		}, "running"},
		"after a change": {func(admin, _ *computer, _ app) { admin.changed("change", "blog/web", "--variable", "A=1") }, "running"},
		"after a change of a stopped app": {func(admin, _ *computer, _ app) {
			admin.changed("stop", "blog/web")
			admin.changed("change", "blog/web", "--variable", "A=1")
		}, "stopped"},
		"after a change that went back": {func(admin, web *computer, _ app) {
			web.failsToRunAppsWith("BREAKS=1")
			if r := admin.change("change", "blog/web", "--variable", "BREAKS=1"); r.exitCode != exitNotDone {
				admin.t.Fatalf("the change exited with %d, want %d", r.exitCode, exitNotDone)
			}
		}, "running"},
		"when it failed and systemd gave up": {func(_, web *computer, a app) {
			if err := web.systemd().keepAppState(appPrefix+a.ID, appState{Active: "failed", Sub: "failed", ExitCode: 1}); err != nil {
				web.t.Fatal(err)
			}
		}, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			test.happens(admin, web, admin.createdApp("blog/web"))
			now := admin.appNow()
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
			if now.State != test.state {
				t.Errorf("the app is %s, want %s", now.State, test.state)
			}
		})
	}
}

func TestAppThatWasNeverReadyHasNoDrift(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunApps()
	if r := admin.createApp("blog/web", "--image", "nginx:1.29"); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	now := admin.appNow()
	if len(now.Drift) != 0 {
		t.Errorf("the app that Nori stopped has the drift %+v, want none", now.Drift)
	}
	if now.State != "failed" {
		t.Errorf("the app is %s, want failed", now.State)
	}
}

// Someone can also change how systemd runs an app without its unit, as systemctl edit,
// systemctl mask and a folder of Quadlet do.
func TestFileThatChangesTheUnitIsDrift(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		file    func(web *computer, id string) string // its path
		content string
		options []string
	}{
		"of systemctl edit": {
			func(web *computer, id string) string {
				return filepath.Join(web.systemd().units(), appPrefix+id+".service.d", "override.conf")
			},
			"[Service]\nMemoryMax=1G\n",
			[]string{"MemoryMax"},
		},
		"of systemctl edit --full": {
			func(web *computer, id string) string {
				return filepath.Join(web.systemd().units(), appPrefix+id+".service")
			},
			"[Service]\nExecStart=/usr/bin/true --password=hunter2\n",
			[]string{"ExecStart"},
		},
		"of quadlet": {
			func(web *computer, id string) string { return filepath.Join(web.unitPath(id)+".d", "10-mine.conf") },
			"[Container]\nEnvironment=PASSWORD=hunter2\n",
			[]string{"Environment PASSWORD"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			path := test.file(web, created.ID)
			web.writes(path, test.content)
			web.reloads()

			drift := admin.appNow().Drift
			if len(drift) != 1 {
				t.Fatalf("the app has the drift %+v, want one difference", drift)
			}
			if got := drift[0]; got.Kind != "unit-changed" || got.File != path || !slices.Equal(got.Options, test.options) {
				t.Errorf("the drift is %+v, want unit-changed in %s with %v", got, path, test.options)
			}
			if shown := admin.nori("", "app", "show", "blog/web", "--json").stdout; strings.Contains(shown, "hunter2") {
				t.Errorf("app show printed a value that someone wrote: %s", shown)
			}
		})
	}
}

func TestChangeOfAnAppWithDriftIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens func(web *computer, id string)
		kind    string
	}{
		"when its unit was changed": {
			func(web *computer, id string) { web.editsUnit(id, "RestartSec=1", "RestartSec=9") }, "unit-changed",
		},
		"when its unit was deleted": {(*computer).deletesUnit, "unit-missing"},
		"when systemd stopped it":   {func(web *computer, id string) { web.asksSystemd("stop", id) }, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			test.happens(web, created.ID)
			before, unit := admin.appNow(), web.traces()
			var content string
			if test.kind != "unit-missing" {
				content = web.unitOfApp(created.ID)
			}

			for _, action := range []string{"change", "start", "stop", "restart"} {
				start := len(admin.auditLog())
				r := admin.change(action, "blog/web", append(slices.Clone(argumentsOf[action]), "--json")...)
				if r.exitCode != exitConflict {
					t.Errorf("app %s exited with %d, want %d", action, r.exitCode, exitConflict)
				}
				var refused struct {
					Text  string       `json:"error"`
					Code  string       `json:"code"`
					Drift []difference `json:"drift"`
				}
				if err := json.Unmarshal([]byte(r.stderr), &refused); err != nil {
					t.Fatal(err)
				}
				if refused.Code != "drift" {
					t.Errorf("the code of app %s is %q, want drift", action, refused.Code)
				}
				if got, want := kindsOf(refused.Drift), []string{test.kind}; !slices.Equal(got, want) {
					t.Errorf("app %s was refused with the drift %v, want %v", action, got, want)
				}
				if want := "nori app apply blog/web"; !strings.Contains(refused.Text, want) {
					t.Errorf("app %s was refused with %q, want it to say what to do: %s", action, refused.Text, want)
				}
				checkEntries(t, admin.auditLog()[start:], []entry{
					{User: "admin", AccessTokenName: "first", Action: action + "-app", Target: "blog/web", Result: "denied"},
				})
			}

			if now := admin.appNow(); *now.Revision != *before.Revision || now.State != before.State || len(now.Drift) != 1 {
				t.Errorf("the app is %+v, want it as it was: %+v", now, before)
			}
			if now := web.traces(); !slices.Equal(now, unit) {
				t.Errorf("the machine has %v, want what it had: %v", now, unit)
			}
			if content != "" && web.unitOfApp(created.ID) != content {
				t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", web.unitOfApp(created.ID), content)
			}
		})
	}
}

func TestSameDocumentForAnAppWithDriftRepairsNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
	web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")
	unit, containers := web.unitOfApp(created.ID), web.containersOf(created.ID)

	r := admin.change("change", "blog/web", "--variable", "LEVEL=info")
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	for _, want := range []string{"The app blog/web is like that already, so nothing changed\n", web.unitPath(created.ID), "nori app apply blog/web"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("app change printed %q, want it to have %q", r.stdout, want)
		}
	}
	answered := readJSON[appOperation](admin, "app", "change", "blog/web", "--variable", "LEVEL=info")
	if answered.Result != "succeeded" || len(answered.Drift) != 1 || answered.Drift[0].Kind != "unit-changed" {
		t.Errorf("in JSON, the answer is %+v, want it to have succeeded, with the drift", answered)
	}
	if now := web.unitOfApp(created.ID); now != unit {
		t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", now, unit)
	}
	if now := web.containersOf(created.ID); now != containers {
		t.Errorf("the app had %d containers, want %d as before", now, containers)
	}
}
