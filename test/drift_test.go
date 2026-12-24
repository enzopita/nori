package test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// drift is one way in which an app is not as Nori recorded it.
type drift struct {
	Kind    string   `json:"kind"`
	File    string   `json:"file"`
	Options []string `json:"options"`
}

// kindsOf returns the kinds of some differences, in order.
func kindsOf(drift []drift) []string {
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

// writtenOfApp returns where the machine keeps a description of the unit that Nori gave to an
// app.
func (c *computer) writtenOfApp(id string) string {
	return filepath.Join(c.home, ".local", "share", "nori-apps", id, "written.json")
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
		want   func(web *computer, id string) drift
	}{
		"another value": {
			func(web *computer, id string) { web.editsUnit(id, "RestartSec=1", "RestartSec=9") },
			func(web *computer, id string) drift {
				return drift{"unit-changed", web.unitPath(id), []string{"RestartSec"}}
			},
		},
		"another value of a variable": {
			func(web *computer, id string) { web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2") },
			func(web *computer, id string) drift {
				return drift{"unit-changed", web.unitPath(id), []string{"Environment LEVEL"}}
			},
		},
		"a new line and one that is gone": {
			func(web *computer, id string) {
				web.editsUnit(id, "NoNewPrivileges=true\n", "Volume=/srv:/data\n")
			},
			func(web *computer, id string) drift {
				return drift{"unit-changed", web.unitPath(id), []string{"NoNewPrivileges", "Volume"}}
			},
		},
		"that it starts with the machine": {
			func(web *computer, id string) { web.editsUnit(id, "\n[Install]\nWantedBy=default.target\n", "") },
			func(web *computer, id string) drift {
				return drift{"unit-changed", web.unitPath(id), []string{"WantedBy"}}
			},
		},
		"only a comment": {
			func(web *computer, id string) { web.editsUnit(id, "# Written by nori", "# Changed by me, not by nori") },
			func(web *computer, id string) drift {
				return drift{"unit-changed", web.unitPath(id), nil}
			},
		},
		"the whole file is gone": {
			(*computer).deletesUnit,
			func(web *computer, id string) drift {
				return drift{"unit-missing", web.unitPath(id), nil}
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
			got := now.Drift[0]
			if got.Kind != want.Kind {
				t.Errorf("the drift has the kind %q, want %q", got.Kind, want.Kind)
			}
			if got.File != want.File {
				t.Errorf("the drift has the file %q, want %q", got.File, want.File)
			}
			if !slices.Equal(got.Options, want.Options) {
				t.Errorf("the drift has the options %q, want %q", got.Options, want.Options)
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

// updatesContainer changes how much memory the container of an app can use, as podman
// update does.
func (c *computer) updatesContainer(id string) {
	c.t.Helper()
	c.keepsFile("memory-of-"+appPrefix+id, "1073741824")
}

func TestContainerThatIsNotAsItsRevisionIsDrift(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens func(web *computer, id string)
		options []string
	}{
		"because of podman update": {(*computer).updatesContainer, []string{"Memory"}},
		"because it started from a unit that is as it was again": {func(web *computer, id string) {
			web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2")
			web.asksSystemd("stop", id)
			web.asksSystemd("start", id)
			web.editsUnit(id, "LEVEL=hunter2", "LEVEL=info")
		}, []string{"CreateCommand", "Environment LEVEL"}},
		"because it started with its arguments in another order": {func(web *computer, id string) {
			web.editsUnit(id, `"primary" "replica"`, `"replica" "primary"`)
			web.asksSystemd("stop", id)
			web.asksSystemd("start", id)
			web.editsUnit(id, `"replica" "primary"`, `"primary" "replica"`)
		}, []string{"Cmd"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "LEVEL=info", "--", "copy", "primary", "replica")
			admin.createdApp("blog/other")
			test.happens(web, created.ID)

			now := admin.appNow()
			if len(now.Drift) != 1 {
				t.Fatalf("the app has the drift %+v, want one difference", now.Drift)
			}
			got := now.Drift[0]
			if got.Kind != "container-changed" {
				t.Errorf("the drift has the kind %q, want container-changed", got.Kind)
			}
			if !slices.Equal(got.Options, test.options) {
				t.Errorf("the drift has the options %q, want %q", got.Options, test.options)
			}
			if other := readJSON[app](admin, "app", "show", "blog/other"); len(other.Drift) != 0 {
				t.Errorf("the other app has the drift %+v, want none", other.Drift)
			}
			if r := admin.change("restart", "blog/web"); r.exitCode != exitConflict {
				t.Errorf("app restart exited with %d, want %d", r.exitCode, exitConflict)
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
		"after systemctl restart": {func(_, web *computer, a app) {
			web.asksSystemd("stop", a.ID)
			web.asksSystemd("start", a.ID)
		}, "running"},
		"after an update of Podman, which says the same in other words": {func(_, web *computer, a app) {
			web.installPodman("5.7.0")
			web.keepsFile("memory-of-"+appPrefix+a.ID, "null")
		}, "running"},
		"after nori stopped it": {func(admin, _ *computer, _ app) { admin.changed("stop", "blog/web") }, "stopped"},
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
		"when an agent was killed while it wrote its unit": {func(_, web *computer, a app) { web.leavesUnitUnfinished(a.ID) }, "running"},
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

// Until an operation ends, the server has the unit from before, and the machine can
// already have the new one, or no container.
func TestAppThatNoriIsChangingHasNoDrift(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"change", "go-back", "update-image", "restart", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			admin, web, created := i.admin, i.web, i.hasAppFor(action)
			release := web.holdsStarts()
			args := append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)
			started := readJSON[appOperation](admin, args...)
			admin.waitForStep(started.ID, "starting")
			if state := web.systemd().appState(appPrefix + created.ID).Active; state == "active" {
				t.Fatal("the container from before still runs, want it to have ended already")
			}
			if drift := admin.appNow().Drift; len(drift) > 0 {
				t.Errorf("in the middle of the operation, the app has the drift %+v, want none", drift)
			}
			release()
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if drift := admin.appNow().Drift; len(drift) > 0 {
				t.Errorf("after the operation, the app has the drift %+v, want none", drift)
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
			got := drift[0]
			if got.Kind != "unit-changed" {
				t.Errorf("the drift has the kind %q, want unit-changed", got.Kind)
			}
			if got.File != path {
				t.Errorf("the drift has the file %q, want %q", got.File, path)
			}
			if !slices.Equal(got.Options, test.options) {
				t.Errorf("the drift has the options %q, want %q", got.Options, test.options)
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
			admin.changed("change", "blog/web", "--variable", "A=1") // so that there is a revision to go back to
			test.happens(web, created.ID)
			before, unit := admin.appNow(), web.traces()
			var content string
			if test.kind != "unit-missing" {
				content = web.unitOfApp(created.ID)
			}

			for _, action := range []string{"change", "go-back", "update-image", "start", "stop", "restart"} {
				t.Run(action, func(t *testing.T) {
					admin := admin.in(t)
					start := len(admin.auditLog())
					r := admin.change(action, "blog/web", append(slices.Clone(argumentsOf[action]), "--json")...)
					if r.exitCode != exitConflict {
						t.Errorf("exited with %d, want %d", r.exitCode, exitConflict)
					}
					var refused struct {
						Text  string  `json:"error"`
						Code  string  `json:"code"`
						Drift []drift `json:"drift"`
					}
					if err := json.Unmarshal([]byte(r.stderr), &refused); err != nil {
						t.Fatal(err)
					}
					if refused.Code != "drift" {
						t.Errorf("the code is %q, want drift", refused.Code)
					}
					if got, want := kindsOf(refused.Drift), []string{test.kind}; !slices.Equal(got, want) {
						t.Errorf("it was refused with the drift %v, want %v", got, want)
					}
					if want := "nori app apply blog/web"; !strings.Contains(refused.Text, want) {
						t.Errorf("it was refused with %q, want it to say what to do: %s", refused.Text, want)
					}
					checkEntries(t, admin.auditLog()[start:], []entry{
						{User: "admin", AccessTokenName: "first", Action: action + "-app", Target: "blog/web", Result: "denied"},
					})
				})
			}

			now := admin.appNow()
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if now.State != before.State {
				t.Errorf("the app is %s, want %s", now.State, before.State)
			}
			if len(now.Drift) != 1 {
				t.Errorf("the app has the drift %+v, want one", now.Drift)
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

func TestAskingAnAppWithDriftForWhatItHasRepairsNothing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args []string
		says string
	}{
		"with the same document": {
			[]string{"change", "blog/web", "--variable", "LEVEL=info"}, "The app blog/web is like that already, so nothing changed\n",
		},
		"with its own revision": {[]string{"go-back", "blog/web", "1"}, "The app blog/web is as its revision 1 already, so nothing changed\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
			web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")
			unit, containers := web.unitOfApp(created.ID), web.containersOf(created.ID)

			r := admin.change(test.args[0], test.args[1], test.args[2:]...)
			if r.exitCode != 0 {
				t.Fatalf("app %s exited with %d: %s", test.args[0], r.exitCode, r.stderr)
			}
			for _, want := range []string{test.says, web.unitPath(created.ID), "nori app apply blog/web"} {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("app %s printed %q, want it to have %q", test.args[0], r.stdout, want)
				}
			}
			answered := readJSON[appOperation](admin, append([]string{"app"}, test.args...)...)
			if answered.Result != "succeeded" {
				t.Errorf("in JSON, the answer has %s (%s), want succeeded", answered.Result, answered.Reason)
			}
			if len(answered.Drift) != 1 {
				t.Fatalf("in JSON, the answer has the drift %+v, want one", answered.Drift)
			}
			if answered.Drift[0].Kind != "unit-changed" {
				t.Errorf("in JSON, the drift has the kind %q, want unit-changed", answered.Drift[0].Kind)
			}
			if now := web.unitOfApp(created.ID); now != unit {
				t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", now, unit)
			}
			if now := web.containersOf(created.ID); now != containers {
				t.Errorf("the app had %d containers, want %d as before", now, containers)
			}
		})
	}
}

// driftOfApp are the ways to change an app that runs outside Nori, by what they do.
var driftOfApp = map[string]func(web *computer, id string){
	"its unit was changed": func(web *computer, id string) { web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2") },
	"its unit was emptied": func(web *computer, id string) { web.writesUnit(id, "[Container]\nImage=alpine\n") },
	"its unit was deleted": (*computer).deletesUnit,
	"its unit was deleted and it was stopped": func(web *computer, id string) {
		web.asksSystemd("stop", id)
		web.deletesUnit(id)
	},
	"systemd stopped it": func(web *computer, id string) { web.asksSystemd("stop", id) },
	"someone used systemctl edit": func(web *computer, id string) {
		web.writes(filepath.Join(web.systemd().units(), appPrefix+id+".service.d", "override.conf"), "[Service]\nMemoryMax=1G\n")
	},
	"someone used systemctl edit --full": func(web *computer, id string) {
		web.writes(filepath.Join(web.systemd().units(), appPrefix+id+".service"), "[Service]\nExecStart=/usr/bin/true\n")
	},
	"someone used podman update": (*computer).updatesContainer,
	"someone added a file for Quadlet": func(web *computer, id string) {
		web.writes(filepath.Join(web.unitPath(id)+".d", "10-mine.conf"), "[Container]\nEnvironment=LEVEL=debug\n")
	},
}

func TestAppIsAsRecordedOnceItIsAppliedAgain(t *testing.T) {
	t.Parallel()
	for name, happens := range driftOfApp {
		t.Run("after "+name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
			unit, traces, containers, downloads := web.unitOfApp(created.ID), web.traces(), web.containersOf(created.ID), web.downloads()
			happens(web, created.ID)
			if len(admin.appNow().Drift) == 0 {
				t.Fatal("the app has no drift")
			}
			start := len(admin.auditLog())

			r := admin.change("apply", "blog/web")
			if r.exitCode != 0 {
				t.Fatalf("app apply exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Applied again what Nori recorded of the app blog/web on web, and it is running\n"; r.stdout != want {
				t.Errorf("app apply printed %q, want %q", r.stdout, want)
			}
			now := admin.appNow()
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if *now.Revision != *created.Revision {
				t.Errorf("the app is at the revision %+v, want still %+v", *now.Revision, *created.Revision)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if got := web.containersOf(created.ID) - containers; got != 1 {
				t.Errorf("the app has %d new containers, want 1", got)
			}
			if got := web.downloads(); got != downloads {
				t.Errorf("the machine downloaded %d images, want none, because it has the version", got-downloads)
			}
			operation := admin.auditLog()[start].Operation
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "apply-app", Target: "blog/web", Operation: operation, Result: "accepted"},
				{User: "admin", AccessTokenName: "first", Action: "apply-app", Target: "blog/web", Operation: operation, Result: "succeeded"},
			})
		})
	}
}

func TestStoppedAppStaysStoppedOnceItIsAppliedAgain(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(web *computer, id string){
		"after systemd started it":   func(web *computer, id string) { web.asksSystemd("start", id) },
		"after its unit was changed": func(web *computer, id string) { web.editsUnit(id, "RestartSec=1", "RestartSec=9") },
		"after its unit was deleted": (*computer).deletesUnit,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			admin.changed("stop", "blog/web")
			happens(web, created.ID)
			containers := web.containersOf(created.ID)

			r := admin.change("apply", "blog/web")
			if r.exitCode != 0 {
				t.Fatalf("app apply exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Applied again what Nori recorded of the app blog/web on web. It stays stopped until someone starts it\n"; r.stdout != want {
				t.Errorf("app apply printed %q, want %q", r.stdout, want)
			}
			now := admin.appNow()
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
			if now.State != "stopped" {
				t.Errorf("the app is %s, want stopped", now.State)
			}
			if web.startsWithMachine(created.ID) {
				t.Error("the app starts with the machine")
			}
			if got := web.containersOf(created.ID); got != containers {
				t.Errorf("the app was started %d times, want none", got-containers)
			}
		})
	}
}

func TestAppliedAppThatDoesNotBecomeReadyGoesOnBeingStarted(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	web.failsToRunApps()

	r := admin.change("apply", "blog/web")
	if r.exitCode != exitNotDone {
		t.Errorf("app apply exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{"the app blog/web is as Nori recorded it again, but did not become ready", "nori app stop blog/web", "nori app logs blog/web"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("app apply printed %q, want it to have %q", r.stderr, want)
		}
	}
	now := admin.appNow()
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	if now.State != "restarting" {
		t.Errorf("the app is %s, want restarting", now.State)
	}
}

func TestApplyingAgainDownloadsAnImageThatIsGone(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.losesImages()

	admin.changed("apply", "blog/web")
	downloaded := web.downloaded()
	if len(downloaded) != 2 {
		t.Fatalf("the machine downloaded %v, want two times", downloaded)
	}
	if got, want := downloaded[len(downloaded)-1], created.Image; got != want {
		t.Errorf("the machine downloaded %s the second time, want the version of the revision, %s", got, want)
	}
	if now := admin.appNow().Image; now != created.Image {
		t.Errorf("the app has the image %s, want %s as before", now, created.Image)
	}
}

// Podman keeps the values that a unit cannot have, and someone can delete them.
func TestApplyingAgainGivesTheAppItsValuesAgain(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	const value = "first\r\nsecond"
	created := admin.createdApp("blog/web", "--variable", "TEXT="+value)
	before := web.secretsOfPodman()
	if len(before) != 1 {
		t.Fatalf("Podman has the secrets %v, want one", before)
	}
	if err := os.Remove(before[0]); err != nil {
		t.Fatal(err)
	}
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")

	admin.changed("apply", "blog/web")
	now := web.secretsOfPodman()
	if len(now) != 1 {
		t.Fatalf("Podman has the secrets %v, want one", now)
	}
	if got, err := os.ReadFile(now[0]); err != nil {
		t.Fatal(err)
	} else if string(got) != value {
		t.Errorf("the secret has %q, want %q", got, value)
	}
	if name := strings.TrimPrefix(filepath.Base(now[0]), "secret-"); !strings.Contains(web.unitOfApp(created.ID), "Secret="+name+",") {
		t.Errorf("the unit does not use the secret %s:\n%s", name, web.unitOfApp(created.ID))
	}
}

func TestNothingStaysOfWhatAnAgentDidNotFinishToKeep(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	unfinished := web.writtenOfApp(created.ID) + "-1662682173"
	if err := os.WriteFile(unfinished, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	admin.changed("change", "blog/web", "--variable", "A=1")
	if _, err := os.Stat(unfinished); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("reading the unfinished file gives %v, want it gone", err)
	}
}

// A machine says everything of its apps in one answer.
func TestAppWhoseFilesCannotBeReadHidesNoOther(t *testing.T) {
	t.Parallel()
	folderInstead := func(path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) }
	for name, test := range map[string]struct {
		damage func(web *computer, id string) error
		drift  []string
	}{
		"because its unit is a folder": {func(web *computer, id string) error { return folderInstead(web.unitPath(id)) }, []string{"unit-changed"}},
		"because a file has the place of its folder": {func(web *computer, id string) error {
			folder := filepath.Dir(web.fileOfApp(id))
			return errors.Join(os.RemoveAll(folder), os.WriteFile(folder, nil, 0o600))
		}, []string{"file-changed"}},
		"because what Nori keeps of its unit is damaged": {func(web *computer, id string) error {
			return os.WriteFile(web.writtenOfApp(id), []byte("{"), 0o600)
		}, []string{}},
		"because what Nori keeps of its unit is a folder": {func(web *computer, id string) error {
			return folderInstead(web.writtenOfApp(id))
		}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			damaged := admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
			admin.createdApp("blog/db")
			if err := test.damage(web, damaged.ID); err != nil {
				t.Fatal(err)
			}

			listed := map[string]app{}
			for _, a := range admin.apps() {
				listed[a.Name] = a
			}
			if state := listed["db"].State; state != "running" {
				t.Errorf("the other app is %s, want running", state)
			}
			now := listed["web"]
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the app has the drift %v, want %v", got, test.drift)
			}
		})
	}
}

func TestDamagedDescriptionOfAUnitIsReplacedByTheNextChange(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.writes(web.writtenOfApp(created.ID), "{")
	admin.changed("change", "blog/web", "--variable", "A=1")

	web.editsUnit(created.ID, "A=1", "A=2")
	drift := admin.appNow().Drift
	if len(drift) != 1 {
		t.Fatalf("the app has the drift %+v, want one difference", drift)
	}
	if got, want := drift[0].Options, []string{"Environment A"}; !slices.Equal(got, want) {
		t.Errorf("the drift names %q, want %q", got, want)
	}
}

func TestAppWithDriftCanBeRemoved(t *testing.T) {
	t.Parallel()
	for name, happens := range driftOfApp {
		t.Run("after "+name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "LEVEL=info")
			happens(web, created.ID)

			admin.changed("remove", "blog/web")
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine still has %v", traces)
			}
			if left, err := filepath.Glob(filepath.Join(web.systemd().units(), appPrefix+"*")); err != nil {
				t.Fatal(err)
			} else if len(left) != 0 {
				t.Errorf("systemd still has %v, want nothing of the app", left)
			}
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server still has %+v", apps)
			}
		})
	}
}

// Nobody makes an app as Nori recorded it again before a person asks for it.
func TestNoriNeverRepairsDriftByItself(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(admin, web *computer, agent *process){
		"when its agent starts again": func(admin, web *computer, agent *process) {
			agent.stop()
			web.startAgent("agent")
			admin.waitForMachine("web", true)
		},
		"when another app changes": func(admin, _ *computer, _ *process) { admin.changed("restart", "blog/other") },
		"when the project gets another app": func(admin, _ *computer, _ *process) {
			admin.createdApp("blog/third")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			admin.createProject("blog")
			created := admin.createdApp("blog/web")
			admin.createdApp("blog/other")
			web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
			web.asksSystemd("stop", created.ID)
			unit := web.unitOfApp(created.ID)

			happens(admin, web, agent)
			now := admin.appNow()
			if got, want := kindsOf(now.Drift), []string{"unit-changed", "stopped"}; !slices.Equal(got, want) {
				t.Errorf("the app has the drift %v, want still %v", got, want)
			}
			if now.State != "stopped" {
				t.Errorf("the app is %s, want stopped, as someone left it", now.State)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", got, unit)
			}
		})
	}
}

// An older copy of a whole machine has the unit that the app had then, with what Nori
// kept of it, so nothing on the machine itself says that it is old.
func TestAppOfAMachineFromABackupIsDrift(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web", "--variable", "LEVEL=info")
	agent, unit := i.web.backUpAgent(), i.web.unitOfApp(created.ID)
	kept := filepath.Join(i.web.home, ".local", "share", "nori-apps")
	backup := t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(kept)); err != nil {
		t.Fatal(err)
	}
	i.agent.stop()
	since := i.web.startAgent("agent") // each connection has a number, which the backup does not have
	i.admin.waitForMachine("web", true)
	i.admin.changed("change", "blog/web", "--variable", "LEVEL=debug")

	since.stop()
	if err := errors.Join(os.RemoveAll(kept), os.CopyFS(kept, os.DirFS(backup))); err != nil {
		t.Fatal(err)
	}
	i.web.writesUnit(created.ID, unit)
	i.web.restoreAgent(agent)
	restored := i.web.startAgentOffline()
	restored.waitForMessage(saysOldNumber)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	restored.stop()
	i.web.startAgent("agent")
	i.admin.waitForMachine("web", true)

	if got, want := kindsOf(i.admin.appNow().Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
		t.Errorf("the app has the drift %v, want %v", got, want)
	}
	if r := i.admin.change("restart", "blog/web"); r.exitCode != exitConflict {
		t.Errorf("app restart exited with %d, want %d", r.exitCode, exitConflict)
	}
	i.admin.changed("apply", "blog/web")
	now := i.admin.appNow()
	if len(now.Drift) != 0 {
		t.Errorf("once it is applied again, the app has the drift %+v, want none", now.Drift)
	}
	if !strings.Contains(i.web.unitOfApp(created.ID), "LEVEL=debug") {
		t.Errorf("the unit does not have the current revision:\n%s", i.web.unitOfApp(created.ID))
	}
}

// Someone can change an app after the server asked for it and before the machine begins.
func TestMachineDoesNotBeginToChangeAnAppWithDrift(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	release := i.web.holdsChecks() // so that the machine waits before it looks at the app
	started := readJSON[appOperation](i.admin, "app", "restart", "blog/web", "--no-wait")
	i.web.waitForRecord(started.ID, `"allowed":true`)
	i.web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	unit, containers := i.web.unitOfApp(created.ID), i.web.containersOf(created.ID)
	release()

	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	o := i.admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "the app is not as Nori recorded it, so nothing changed"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
	if got := i.web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", got, unit)
	}
	if got := i.web.containersOf(created.ID); got != containers {
		t.Errorf("the app got %d new containers, want none", got-containers)
	}
}

// A download can take minutes, and someone can change the app meanwhile.
func TestChangeDoesNotReplaceWhatSomeoneWroteWhileItDownloaded(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	containers := web.containersOf(created.ID)
	release := web.holdsDownloads()
	started := readJSON[appOperation](admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	admin.waitForStep(started.ID, "downloading")
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	unit := web.unitOfApp(created.ID)
	release()

	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	o := admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "the app is not as Nori recorded it, so nothing changed"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", got, unit)
	}
	if got := web.containersOf(created.ID); got != containers {
		t.Errorf("the app got %d new containers, want none", got-containers)
	}
	if got, want := kindsOf(admin.appNow().Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
		t.Errorf("the app has the drift %v, want %v", got, want)
	}
}

// Whoever controls a machine must not get anything to a terminal with what it says of an
// app.
func TestDriftThatAMachineCannotSayIsNotShown(t *testing.T) {
	t.Parallel()
	const created = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`
	for name, test := range map[string]struct {
		drift string
		state string
	}{
		"unless it is right":                       {`{"kind":"unit-changed","file":"/hidden","options":["Environment A"]}`, "running"},
		"because its kind is none":                 {`{"kind":"hidden"}`, "unknown"},
		"because its file controls the terminal":   {`{"kind":"unit-changed","file":"\u001b[2Jhidden"}`, "unknown"},
		"because an option controls the terminal":  {`{"kind":"unit-changed","options":["\u001b[2Jhidden"]}`, "unknown"},
		"because an option is longer than any one": {`{"kind":"unit-changed","options":["hidden` + strings.Repeat("x", 300) + `"]}`, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			machine := &hostile.Machine{
				Certificate: admin.joinByHand(s, "web"),
				Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
				Progress:    created,
			}
			leave := connectHostile(t, s, machine)
			admin.waitForMachine("web", true)
			id := admin.createdApp("blog/web").ID
			leave()
			admin.waitForMachine("web", false)
			machine.Answers[hostile.Apps] = `{"` + id + `":{"state":"running","drift":[` + test.drift + `]}}`
			t.Cleanup(connectHostile(t, s, machine))
			admin.waitForMachine("web", true)

			if state := admin.appNow().State; state != test.state {
				t.Errorf("the app is %s, want %s", state, test.state)
			}
			shown := admin.nori("", "app", "show", "blog/web").stdout
			if got, want := strings.Contains(shown, "hidden"), test.state == "running"; got != want {
				t.Errorf("app show printed %q, want what the machine says to be there: %t", shown, want)
			}
		})
	}
}
