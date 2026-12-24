package test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// jobActions are the ones that run the job blog/migrate, with what each command needs.
var jobActions = map[string][]string{
	"create": {"--image", "nginx:1.29", "--job"},
	"run":    nil,
	"change": {"--variable", "TO=2", "--run"},
}

// startsAgain leaves the job with an ID as it is right after its machine started again. Linux
// gives each start an ID, and the clock can be hours behind then, so it says nothing.
func (c *computer) startsAgain(id string) {
	c.t.Helper()
	c.losesApp(id)
	c.write(filepath.Join(c.home, bootName), "33a0ebd6-9e43-4e0c-8a4f-3f7c0c6f8d0b\n", 0o600)
}

func TestJobNeverRunsTwiceForOneOperation(t *testing.T) {
	t.Parallel()
	ends := func(exitCode int) func(*computer, string) {
		return func(web *computer, id string) { web.endsJob(id, exitCode) }
	}
	goesOn := func(*computer, string) {}
	for moment, test := range map[string]struct {
		step           string
		meanwhile      func(web *computer, jobID string) // until the agent is back
		after          func(web *computer, jobID string)
		result, reason string
	}{
		"while it starts":                   {"starting", goesOn, ends(0), "succeeded", ""},
		"while it runs":                     {"running", goesOn, ends(0), "succeeded", ""},
		"before it ended well":              {"running", ends(0), goesOn, "succeeded", ""},
		"before it failed":                  {"running", ends(3), goesOn, "failed", "it ended with the exit code 3"},
		"before something stopped it":       {"running", (*computer).losesApp, goesOn, "failed", "it was interrupted, because something stopped it on the machine, so nobody knows how far it got"},
		"before its machine started again":  {"running", (*computer).startsAgain, goesOn, "failed", "it was interrupted, because its machine started again while it ran, so nobody knows how far it got"},
		"while it starts, with its machine": {"starting", (*computer).startsAgain, goesOn, "failed", "it was interrupted, because its machine started again while it ran"},
	} {
		for action, args := range jobActions {
			t.Run(action+" "+moment, func(t *testing.T) {
				t.Parallel()
				i, before := startsInterruption(t), 0
				if action != "create" {
					before = i.web.containersOf(i.admin.createdApp("blog/migrate", "--job").ID)
				}
				i.web.holdsJobs()
				release := i.web.holdsStarts()
				started := readJSON[appOperation](i.admin, append([]string{"app", action, "blog/migrate", "--no-wait"}, args...)...)
				waitUntil(t, "systemd is asked for the job", func() bool { return i.web.systemd().makesWait("starts-held") })
				if test.step == "running" {
					release()
					i.admin.waitForStep(started.ID, "running")
				}

				kill(i.agent.cmd)
				<-i.agent.exited
				if test.step == "starting" {
					release()
				}
				waitUntil(t, "systemd has the container", func() bool {
					return i.web.systemd().appState(appPrefix+started.AppID).Active == "active"
				})
				test.meanwhile(i.web, started.AppID)
				i.web.startAgent("agent")
				i.admin.waitForMachine("web", true)
				test.after(i.web, started.AppID)

				o := i.admin.ended(started.ID)
				if o.Result != test.result {
					t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
				}
				if !strings.Contains(o.Reason, test.reason) {
					t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
				}
				state := "finished"
				if test.result == "failed" {
					state = "failed"
				}
				if now := i.admin.jobNow().State; now != state {
					t.Errorf("the job is %s, want %s", now, state)
				}
				if got := i.web.containersOf(started.AppID) - before; got != 1 {
					t.Errorf("the operation started %d containers, want 1", got)
				}
			})
		}
	}
}

// The machine forgets how the job ended when it starts again, so the agent finds it out
// also while the server is stopped.
func TestAgentKeepsHowAJobEndedWithoutTheServer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.holdsJobs()
	started := i.admin.startsJob()
	i.admin.waitForStep(started.ID, "running")

	i.server.stop()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.endsJob(started.AppID, 0)
	agent := i.web.startAgentOffline()
	i.web.waitForRecord(started.ID, `"result":"succeeded"`)
	agent.stop()
	i.web.losesApp(started.AppID)

	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.web.startAgent("agent")
	if o := i.admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestJobStaysAsItEndedAfterEverythingStartsAgain(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]string{"well": "finished", "with an error": "failed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			if state == "failed" {
				i.web.failsToRunApps()
			}
			i.admin.createApp("blog/migrate", "--image", "nginx:1.29", "--job")
			job := i.admin.jobNow()

			i.agent.stop()
			i.server.stop()
			i.web.losesApp(job.ID)
			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			i.web.startAgent("agent")
			i.admin.waitForMachine("web", true)
			// Another app that the machine creates shows that it had the time.
			i.admin.createApp("blog/later", "--image", "nginx:1.29")
			now := i.admin.jobNow()
			if now.State != state {
				t.Errorf("the job is %s, want %s", now.State, state)
			}
			if *now.LastRun != *job.LastRun {
				t.Errorf("the job has the last run %+v, want %+v", *now.LastRun, *job.LastRun)
			}
			if got := i.web.containersOf(job.ID); got != 1 {
				t.Errorf("the job had %d containers, want 1", got)
			}
		})
	}
}

// A loss of power leaves the container, and nothing starts the job again, which would
// replace it.
func TestInterruptedJobLeavesNoContainer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.holdsJobs()
	started := i.admin.startsJob()
	i.admin.waitForStep(started.ID, "running")

	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.losesApp(started.AppID)
	name := appPrefix + started.AppID
	i.web.podmanLists([]byte(`[{"Names":["` + name + `"],"Image":"nginx","State":"exited","Labels":{"nori.app":"` + started.AppID + `"}},
		{"Names":["of-someone-else"],"Image":"nginx","State":"exited"}]`))
	i.web.startAgent("agent")

	if o := i.admin.ended(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	var removed []string
	for _, asked := range i.web.askedOfPodman() {
		if strings.HasPrefix(asked, "rm ") {
			removed = append(removed, asked)
		}
	}
	if want := []string{"rm --force --ignore --volumes " + name}; !slices.Equal(removed, want) {
		t.Errorf("the agent asked Podman for %q, want %q", removed, want)
	}
}

func TestLongJobDoesNotHoldTheOtherApps(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.holdsJobs()
	started := admin.startsJob()
	admin.waitForStep(started.ID, "running")

	for _, action := range []string{"change", "stop", "start", "restart"} {
		admin.changed(action, "blog/web", argumentsOf[action]...)
	}
	admin.createdApp("blog/db")
	admin.changed("remove", "blog/db")
	admin.changed("stop", "blog/web")
	admin.changed("change", "blog/web", "--depends-on", "migrate=ended-well")
	if o := admin.operation(started.ID); o.Result != "running" {
		t.Errorf("the operation of the job has %s (%s), want running", o.Result, o.Reason)
	}
	web.endsJob(started.AppID, 0)
	if o := admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation of the job has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

// The volume stays from when the job runs, however the job ends.
func TestVolumeOfALongJobIsForTheOtherApps(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			if action == "change" {
				admin.createdApp("blog/migrate", "--job")
			}
			web.holdsJobs()
			release := web.holdsDownloads()
			started := readJSON[appOperation](admin, append([]string{"app", action, "blog/migrate", "--volume", "data:/data", "--no-wait"}, jobActions[action]...)...)
			admin.waitForStep(started.ID, "downloading")
			refused := admin.createApp("blog/web", "--image", "nginx:1.29", "--volume", "data:/data", "--json")
			checkFailureSays(t, refused, "operation-running", started.ID)

			release()
			admin.waitForStep(started.ID, "running")
			created := admin.createdApp("blog/web", "--volume", "data:/data")
			r := admin.change("stop", "blog/migrate")
			if r.exitCode != 0 {
				t.Errorf("app stop exited with %d: %s", r.exitCode, r.stderr)
			}
			volumes := admin.volumes()
			if len(volumes) != 1 {
				t.Fatalf("the server has the volumes %+v, want one", volumes)
			}
			if got, want := volumes[0].Apps, []string{"migrate", "web"}; !slices.Equal(got, want) {
				t.Errorf("the volume is of the apps %q, want %q", got, want)
			}
			if len(created.Volumes) != 1 {
				t.Fatalf("the app has the volumes %+v, want one", created.Volumes)
			}
			if got, want := created.Volumes[0].Name, "data"; got != want {
				t.Errorf("the app has the volume %s, want %s", got, want)
			}
		})
	}
}
