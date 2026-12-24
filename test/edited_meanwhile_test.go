package test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// editsMeanwhile are what someone can do to a stopped app while its agent is away, by what
// it is. Each one gets the unit that the app had before the operation.
var editsMeanwhile = map[string]func(web *computer, id, before string){
	"edited the unit":          func(web *computer, id, _ string) { web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2") },
	"added a file for Quadlet": func(web *computer, id, _ string) { driftOfApp["someone added a file for Quadlet"](web, id) },
	"deleted the unit":         func(web *computer, id, _ string) { web.deletesUnit(id) },
	"put the unit back":        func(web *computer, id, before string) { web.writesUnit(id, before) },
	"edited the unit, and started the app": func(web *computer, id, _ string) {
		web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2")
		web.asksSystemd("start", id)
	},
}

// stopsWhile leaves an operation on the app blog/web after systemd stopped the app, with an
// agent that something killed. The agent wrote down either that the app stopped, and that the
// new container started, or neither.
var stopsWhile = map[string]func(i *interruption, id string, starts func() (operation string)) (operation string){
	"before the agent knew that the app stopped": func(i *interruption, id string, starts func() string) string {
		i.t.Helper()
		release := i.web.makesSystemd("stops-held")
		operation := starts()
		waitUntil(i.t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
		kill(i.agent.cmd)
		<-i.agent.exited
		release()
		waitUntil(i.t, "the app stops", func() bool { return i.web.systemd().appState(appPrefix+id) == stoppedApp })
		return operation
	},
	"while the new container was not ready": func(i *interruption, id string, starts func() string) string {
		i.t.Helper()
		i.web.checksAppsWith("exit 1")
		operation := starts()
		i.web.waitForRecord(operation, `"checking"`)
		i.web.waitForRecord(operation, `"tried"`)
		kill(i.agent.cmd)
		<-i.agent.exited
		i.web.asksSystemd("stop", id)
		i.web.checksAppsWith("")
		return operation
	},
}

// hasEditableApp creates the app blog/web, which has a secret and a config file.
func (i *interruption) hasEditableApp() app {
	i.t.Helper()
	i.web.checksAppsWith("")
	i.admin.createSecret("blog/PASSWORD", secretValue)
	return i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "LEVEL=info", "-e", "A="+asSecret("PASSWORD"),
		"--file", i.admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
}

// Whoever applies an app again asks for what Nori recorded, however often that is interrupted.
func TestInterruptedApplyDiscardsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	edits := map[string]func(web *computer, id, before string){
		"edited a config file": func(web *computer, id, _ string) { web.editsFileOfApp(id, "level=1", "level=9") },
		"edited the unit, and put it back without systemd": func(web *computer, id, _ string) {
			prepared := web.unitOfApp(id)
			web.editsUnit(id, "LEVEL=info", "LEVEL=hunter2")
			web.writes(web.unitPath(id), prepared)
		},
	}
	maps.Copy(edits, editsMeanwhile)
	for moment, stops := range stopsWhile {
		for name, edit := range edits {
			t.Run(name+" "+moment, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				created := i.hasEditableApp()
				// So that the unit from before is another one, and names another secret.
				i.admin.changed("change", "blog/web", "-e", "B=1")
				before := i.web.unitOfApp(created.ID)
				operation := stops(i, created.ID, func() string {
					return readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
				})
				edit(i.web, created.ID, before)

				i.web.startAgent("agent")
				i.web.waitForRecord(operation, `"closed":true`)
				if o := i.admin.operation(operation); o.Result != "succeeded" {
					t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
				}
				now := i.admin.appNow()
				if now.State != "healthy" {
					t.Errorf("the app is %s, want healthy", now.State)
				}
				if len(now.Drift) != 0 {
					t.Errorf("the app has the drift %+v, want none", now.Drift)
				}
				if got, want := i.web.unitInContainer(created.ID), i.web.unitOfApp(created.ID); got != want {
					t.Errorf("the container has the unit\n%s\nwant the one of the app:\n%s", got, want)
				}
				if got := i.web.variablesInSecrets(created.ID)["A"]; got != secretValue {
					t.Errorf("the app receives %q, want %q", got, secretValue)
				}
				if got := i.web.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
					t.Errorf("the machine has the values %q, want only the one of the app", got)
				}
				if got := i.web.filesOfApps(); !slices.Equal(got, []string{"level=1"}) {
					t.Errorf("the machine has the config files %q, want only the one of the app", got)
				}
			})
		}
	}
}

// Whoever replaces a secret asks for another value, and not to lose what someone did by hand.
func TestInterruptedReplacementKeepsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	for moment, stops := range stopsWhile {
		for name, edit := range editsMeanwhile {
			t.Run(name+" "+moment, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				created := i.hasEditableApp()
				before := i.web.unitOfApp(created.ID)
				var whole appOperation
				operation := stops(i, created.ID, func() string {
					whole = i.admin.startsReplacement()
					return whole.partOf("web")
				})
				edit(i.web, created.ID, before)
				state, units := i.web.systemd().appState(appPrefix+created.ID), i.web.unitsOfApp(created.ID)
				containers := i.web.containersOf(created.ID)

				i.web.startAgent("agent")
				i.web.waitForRecord(operation, `"closed":true`)
				i.admin.waitForResult(whole.ID, "failed")
				o := i.admin.operation(whole.ID)
				if got := o.results()["web"]; got != "outdated" {
					t.Errorf("the part of web has %q, want outdated", got)
				}
				is := "It is stopped"
				if state.Active == "active" {
					is = "It runs, and nobody knows with which value"
				}
				if want := "so Nori left it as it is. " + is; !strings.Contains(o.Reason, want) {
					t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
				}
				if got := i.web.systemd().appState(appPrefix + created.ID); got != state {
					t.Errorf("the app is %+v, want it as someone left it, %+v", got, state)
				}
				if got := i.web.containersOf(created.ID); got != containers {
					t.Errorf("the app had %d containers, want still %d", got, containers)
				}
				if got := i.web.unitsOfApp(created.ID); !slices.Equal(got, units) {
					t.Errorf("the app has the units %q, want them as someone left them, %q", got, units)
				}
				if got := i.web.valuesInPodman(); !slices.Contains(got, secretValue) || !slices.Contains(got, newSecretValue) {
					t.Errorf("the machine has the values %q, want the one from before and the new one", got)
				}
				watched := i.admin.nori("", "operation", "watch", whole.ID)
				if watched.exitCode != exitNotDone {
					t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotDone)
				}
				if want := "web on web: outdated. Nobody knows which value it has until someone applies it again: nori app apply blog/web"; !strings.Contains(watched.stderr, want) {
					t.Errorf("operation watch printed %q, want it to say %q", watched.stderr, want)
				}
				i.checkOutdated("blog/web", "PASSWORD")

				i.admin.changed("apply", "blog/web")
				i.checkOutdated("blog/web")
				now := i.admin.appNow()
				if now.State != "healthy" {
					t.Errorf("once it is applied again, the app is %s, want healthy", now.State)
				}
				if len(now.Drift) != 0 {
					t.Errorf("once it is applied again, the app has the drift %+v, want none", now.Drift)
				}
				if got, want := i.web.unitInContainer(created.ID), i.web.unitOfApp(created.ID); got != want {
					t.Errorf("once it is applied again, the container has the unit\n%s\nwant the one of the app:\n%s", got, want)
				}
				if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
					t.Errorf("once it is applied again, the app receives %q, want the new value", got)
				}
				if got := i.web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue}) {
					t.Errorf("once it is applied again, the machine has the values %q, want only the new one", got)
				}
			})
		}
	}
}

// The unit from before is the right one until the operation wrote another one, and nobody can
// have the new value yet.
func TestReplacementInterruptedBeforeTheAppHasItsUnit(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens        func(web *computer, id, before string)
		result, reason string
		drift, values  []string
	}{
		"nothing happened":                     {func(*computer, string, string) {}, "updated", "", []string{}, []string{newSecretValue}},
		"the machine has the unit from before": {editsMeanwhile["put the unit back"], "updated", "", []string{}, []string{newSecretValue}},
		"someone edited the unit": {
			editsMeanwhile["edited the unit"], "outdated", "the app is not as Nori recorded it, so nothing changed", []string{"unit-changed"}, []string{secretValue, newSecretValue},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			before := i.web.unitOfApp(created.ID)
			release := i.web.makesSystemd("reloads-held")
			whole := i.admin.startsReplacement()
			waitUntil(t, "systemd reads the units", func() bool { return i.web.systemd().makesWait("reloads-held") })
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			test.happens(i.web, created.ID, before)

			i.web.startAgent("agent")
			o := i.admin.ended(whole.ID)
			if got := o.results()["web"]; got != test.result {
				t.Errorf("the part of web has %q (%s), want %q", got, o.Reason, test.result)
			}
			if !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the app has the drift %q, want %q", got, test.drift)
			}
			if got := i.web.valuesInPodman(); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(test.values))) {
				t.Errorf("the machine has the values %q, want %q", got, test.values)
			}
		})
	}
}

// Something kills the agent again while it gives the app everything once more.
func TestApplyInterruptedTwiceDiscardsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.hasEditableApp()
	applies := func() string { return readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID }
	operation := stopsWhile["while the new container was not ready"](i, created.ID, applies)
	i.web.editsUnit(created.ID, "LEVEL=info", "LEVEL=hunter2")
	i.web.asksSystemd("start", created.ID)

	release := i.web.makesSystemd("stops-held")
	agent := i.web.startAgent("agent")
	waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
	kill(agent.cmd)
	<-agent.exited
	release()
	i.web.startAgent("agent")
	i.web.waitForRecord(operation, `"closed":true`)
	if o := i.admin.operation(operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if now := i.admin.appNow(); len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	if got, want := i.web.unitInContainer(created.ID), i.web.unitOfApp(created.ID); got != want {
		t.Errorf("the container has the unit\n%s\nwant the one of the app:\n%s", got, want)
	}
}

// A change goes on with what someone left, which then shows. What that needs stays too.
func TestInterruptedChangeKeepsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaves func(i *interruption) (operation string)
		edit   func(web *computer, id, before, next string)
		result string
		drift  []string
		stay   bool // whether the secrets of both revisions do
	}{
		"the unit from before": {
			(*interruption).leavesAnUnreadyChange, func(web *computer, id, before, _ string) { web.writesUnit(id, before) },
			"succeeded",
			[]string{"unit-changed"},
			true,
		},
		"the unit of the change, while it goes back": {
			(*interruption).leavesAChangeThatGoesBack, func(web *computer, id, _, next string) { web.writesUnit(id, next) },
			"undone",
			[]string{"unit-changed", "container-changed"},
			true,
		},
		"no unit": { // with which systemd starts nothing, so the change goes back
			(*interruption).leavesAnUnreadyChange, func(web *computer, id, _, _ string) { web.deletesUnit(id) },
			"undone",
			[]string{},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			before := i.web.unitOfApp(created.ID)
			i.web.checksAppsWith("exit 1")
			operation := test.leaves(i)
			kill(i.agent.cmd)
			<-i.agent.exited
			i.web.asksSystemd("stop", created.ID)
			secrets := i.web.secretsOfPodman()
			if len(secrets) != 2 {
				t.Fatalf("the machine has the secrets %q, want the one from before and the one of the change", secrets)
			}
			test.edit(i.web, created.ID, before, i.web.nextUnitOf(operation))
			i.web.checksAppsWith("")

			i.web.startAgent("agent")
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the app has the drift %q, want %q", got, test.drift)
			}
			if got := i.web.secretsOfPodman(); slices.Equal(got, secrets) != test.stay {
				t.Errorf("the machine has the secrets %q of %q, want all of them: %t", got, secrets, test.stay)
			}
			if got := i.web.variablesInSecrets(created.ID)["A"]; got != secretValue {
				t.Errorf("the app receives %q, want %q", got, secretValue)
			}
		})
	}
}

// Someone puts the unit from before back once the job has the new one, and before the
// machine deletes what only the one from before needs.
func TestInterruptedJobKeepsWhatItsUnitNeeds(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]func(i *interruption, id string) appOperation{
		"in a change": func(i *interruption, _ string) appOperation {
			i.web.keepsFile("ls-secret-held", "")
			return readJSON[appOperation](i.admin, "app", "change", "blog/migrate", "--no-wait", "--variable", "B=1")
		},
		"in a run that gives it a new value": func(i *interruption, id string) appOperation {
			i.replacesSecretOfRunningJob(id)
			i.web.keepsFile("ls-secret-held", "")
			return readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			job := i.admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
			before := i.web.unitOfApp(job.ID)
			started := starts(i, job.ID)
			i.killsAgentWaitingFor("ls-secret")
			secrets := i.web.secretsOfPodman()
			i.web.writesUnit(job.ID, before)

			i.web.startAgent("agent")
			i.admin.ended(started.ID)
			if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
				t.Errorf("the machine has the secrets %q, want still %q", got, secrets)
			}
			if got := i.web.variablesInSecrets(job.ID)["A"]; got != secretValue {
				t.Errorf("the job receives %q, want %q", got, secretValue)
			}
		})
	}
}

// nextUnitOf returns the unit that an operation prepared for its app.
func (c *computer) nextUnitOf(operation string) string {
	c.t.Helper()
	var kept struct {
		Made struct {
			Next string `json:"next"`
		} `json:"made"`
	}
	if err := json.Unmarshal([]byte(c.record(operation)), &kept); err != nil {
		c.t.Fatal(err)
	}
	if kept.Made.Next == "" {
		c.t.Fatalf("the agent wrote no unit down for the operation: %s", c.record(operation))
	}
	return kept.Made.Next
}

// unitsOfApp returns the unit of an app and what someone added to it, or nothing if there is none.
func (c *computer) unitsOfApp(id string) []string {
	c.t.Helper()
	units := []string{}
	for _, pattern := range []string{c.unitPath(id), c.unitPath(id) + ".d/*"} {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			c.t.Fatal(err)
		}
		for _, path := range paths {
			content, err := os.ReadFile(path)
			if err != nil {
				c.t.Fatal(err)
			}
			units = append(units, string(content))
		}
	}
	return units
}
