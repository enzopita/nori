package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// moments are where an agent can be while it replaces the container of an app, by what
// the stand-in for systemd waits with.
var moments = map[string]string{
	"before the container from before stopped": "reloads-held",
	"before the new container started":         "starts-held",
}

// changesUntil begins a change of the app blog/web, and stops at a moment until the test
// calls release.
func (i *interruption) changesUntil(moment string, args ...string) (started appOperation, release func()) {
	i.t.Helper()
	first := moment
	if moment == "checks-held" { // the machine also looks at the app before it begins
		first = "starts-held"
	}
	release = i.web.makesSystemd(first)
	started = readJSON[appOperation](i.admin, append([]string{"app", "change", "blog/web", "--no-wait"}, args...)...)
	waitUntil(i.t, "systemd waits", func() bool { return i.web.systemd().makesWait(first) })
	if first != moment {
		letsStart := release
		release = i.web.makesSystemd(moment)
		letsStart()
		waitUntil(i.t, "systemd waits again", func() bool { return i.web.systemd().makesWait(moment) })
	}
	return started, release
}

// restoresAgent replaces the agent with one that has a backup, and which does not run yet.
func (i *interruption) restoresAgent(backup string) {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.restoreAgent(backup)
}

// The backup says that the agent is in the middle of a change, which ended long ago.
func TestRestoredAgentDoesNotRepeatAChange(t *testing.T) {
	t.Parallel()
	for moment, held := range moments {
		for change, variable := range map[string]string{"that works": "A=2", "that does not work": "BROKEN=1"} {
			for server, isAway := range map[string]bool{"with the server": false, "without the server": true} {
				t.Run(change+", from "+moment+", "+server, func(t *testing.T) {
					t.Parallel()
					i := startsInterruption(t)
					created := i.admin.createdApp("blog/web", "--variable", "A=1")
					i.web.failsToRunAppsWith("BROKEN=1")
					first, release := i.changesUntil(held, "--variable", variable)
					backup := i.web.backUpAgent()
					release()
					waitUntil(t, "the first change ends", func() bool { return i.admin.operation(first.ID).EndedAt != "" })
					i.admin.changed("change", "blog/web", "--variable", "A=\uffff") // which needs a secret
					unit, containers, secrets := i.web.unitOfApp(created.ID), i.web.containersOf(created.ID), i.web.secretsOfPodman()

					i.restoresAgent(backup)
					if isAway {
						i.server.stop()
						i.checkWaitsForServer(i.web.startAgentOffline(), first.ID)
					} else {
						i.web.startAgent("agent")
						i.web.waitForRecord(first.ID, `"closed":true`)
					}
					if got := i.web.containersOf(created.ID); got != containers {
						t.Errorf("the app had %d containers, want the %d from before the backup was restored", got, containers)
					}
					if got := i.web.unitOfApp(created.ID); got != unit {
						t.Errorf("the unit of the app is\n%s\nwant the one from before the backup was restored:\n%s", got, unit)
					}
					if len(secrets) != 1 {
						t.Errorf("the machine has the secrets %q, want one", secrets)
					}
					if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
						t.Errorf("the machine has the secrets %q, want %q", got, secrets)
					}
				})
			}
		}
	}
}

// The unit of an app that was applied again says only which operation made its revision, and
// not that this one wrote it.
func TestRestoredAgentDoesNotApplyAnAppAgain(t *testing.T) {
	t.Parallel()
	for moment, held := range moments {
		for since, args := range map[string][]string{
			"and nothing happened since":        nil,
			"and the app changed since":         {"change", "blog/web", "--variable", "B=1"},
			"and it was applied once more then": {"apply", "blog/web"},
		} {
			t.Run(moment+", "+since, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				created := i.admin.createdApp("blog/web", "--variable", "A=\uffff") // which needs a secret
				release := i.web.makesSystemd(held)
				first := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait")
				waitUntil(t, "systemd waits", func() bool { return i.web.systemd().makesWait(held) })
				backup := i.web.backUpAgent()
				release()
				waitUntil(t, "the app is applied again", func() bool { return i.admin.operation(first.ID).Result == "succeeded" })
				if args != nil {
					i.admin.changed(args[0], args[1], args[2:]...)
				}
				unit, containers, secrets := i.web.unitOfApp(created.ID), i.web.containersOf(created.ID), i.web.secretsOfPodman()

				i.restoresAgent(backup)
				i.server.stop()
				i.checkWaitsForServer(i.web.startAgentOffline(), first.ID)
				if got := i.web.containersOf(created.ID); got != containers {
					t.Errorf("the app had %d containers, want the %d from before the backup was restored", got, containers)
				}
				if got := i.web.unitOfApp(created.ID); got != unit {
					t.Errorf("the unit of the app is\n%s\nwant the one from before the backup was restored:\n%s", got, unit)
				}
				if len(secrets) != 1 {
					t.Errorf("the machine has the secrets %q, want one", secrets)
				}
				if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
					t.Errorf("the machine has the secrets %q, want %q", got, secrets)
				}
			})
		}
	}
}

// The app fails now, and the backup says that its change is in the middle.
func TestRestoredAgentDoesNotUndoAChangeThatWorked(t *testing.T) {
	t.Parallel()
	for server, isAway := range map[string]bool{"with the server": false, "without the server": true} {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--variable", "A=1")
			first, release := i.changesUntil("starts-held", "--variable", "A=2")
			backup := i.web.backUpAgent()
			release()
			waitUntil(t, "the change ends", func() bool { return i.admin.operation(first.ID).Result == "succeeded" })
			i.web.failsToRunApps()
			i.web.endsApp(created.ID, 1)
			containers := i.web.containersOf(created.ID)

			i.restoresAgent(backup)
			if isAway {
				i.server.stop()
				i.checkWaitsForServer(i.web.startAgentOffline(), first.ID)
			} else {
				i.web.startAgent("agent")
				i.web.waitForRecord(first.ID, `"closed":true`)
			}
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("the app had %d containers, want the %d from before the backup was restored", got, containers)
			}
			checkUnitHas(t, i.web.unitOfApp(created.ID), `Environment="A=2"`)
		})
	}
}

// The app received another value since the change that the backup has in the middle, and still
// has the revision of that change.
func TestRestoredAgentKeepsTheSecretsThatWereReplacedSince(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	first, release := i.changesUntil("checks-held", "--variable", "B=2")
	backup := i.web.backUpAgent()
	release()
	waitUntil(t, "the change ends", func() bool { return i.admin.operation(first.ID).Result == "succeeded" })
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	unit, secrets := i.web.unitOfApp(created.ID), i.web.secretsOfPodman()

	i.restoresAgent(backup)
	i.server.stop()
	i.checkWaitsForServer(i.web.startAgentOffline(), first.ID)
	if len(secrets) != 1 {
		t.Errorf("before the backup was restored, the machine had the secrets %v, want only the one that the app uses", secrets)
	}
	if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
		t.Errorf("the machine has the secrets %v, want still %v", got, secrets)
	}
	if got := i.web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit of the app is\n%s\nwant the one from before the backup was restored:\n%s", got, unit)
	}
}

// The backup is from before the first step, and only a step that replaces something has to be in
// it. What the operation does first can be something else the second time.
func TestRestoredAgentBeginsWithAnotherStep(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		meanwhile func(web *computer)
		steps     []string
		downloads int // in all
	}{
		"because the image is gone":                {(*computer).losesImages, []string{"waiting", "downloading", "stopping", "starting", "checking"}, 3},
		"because there is nothing to wait for now": {func(*computer) {}, []string{"waiting", "stopping", "starting", "checking"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("true")
			db := i.admin.createdApp("blog/db", "--health-cmd", "ready", "--ready-timeout", "1m") // the commands of the test take a while
			i.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			i.web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
			i.admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2", "--depends-on", "db=healthy")
			i.web.passesChecksOfOthers(db.ID)
			i.web.breaksPodmanFor(`image\ inspect\ *`, waitsToGoOn)
			started := readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait")
			i.web.waitForRecord(started.ID, `"allowed":true`)
			backup := i.web.backUpAgent()
			i.web.goesOn()
			i.admin.waitForStep(started.ID, "waiting")

			i.restoresAgent(backup)
			test.meanwhile(i.web)
			i.web.checksAppsWith("true")
			i.web.startAgent("agent")
			o := i.admin.ended(started.ID)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if !slices.Equal(o.steps(), test.steps) {
				t.Errorf("the steps are %q, want %q", o.steps(), test.steps)
			}
			if got := i.web.downloads(); got != test.downloads {
				t.Errorf("the machine downloaded images %d times, want %d", got, test.downloads)
			}
		})
	}
}

// The number of the agent says that it is not the last one, and the server refuses it.
func TestAgentThatWasRefusedDoesNothingWithoutTheServer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	first, release := i.changesUntil("starts-held", "--variable", "A=2")
	backup := i.web.backUpAgent()
	release()
	waitUntil(t, "the change ends", func() bool { return i.admin.operation(first.ID).Result == "succeeded" })
	i.agent.stop()
	i.agent = i.web.startAgent("agent") // which gets a new number
	i.web.losesApp(created.ID)
	containers := i.web.containersOf(created.ID)

	i.restoresAgent(backup)
	agent := i.web.startAgentOffline()
	agent.waitForMessage(saysOldNumber)
	i.server.stop()
	i.checkWaitsForServer(agent, first.ID)
	if got := i.web.containersOf(created.ID); got != containers {
		t.Errorf("the app had %d containers, want the %d from before the backup was restored", got, containers)
	}
}

// refusesAgent begins a change, and ends with a server that refused the agent in the middle
// of it. No agent runs then, and the app waits for a new container.
func (i *interruption) refusesAgent(isRefused func(*interruption)) (created app, started appOperation, release func()) {
	i.t.Helper()
	created = i.admin.createdApp("blog/web")
	started, release = i.changesUntil("starts-held", "--variable", "A=2")
	backup := i.web.backUpAgent()
	i.agent.stop()
	i.agent = i.web.startAgent("agent") // which gets a new number
	i.restoresAgent(backup)
	isRefused(i)
	return created, started, release
}

// hearsThatItIsOld makes the server refuse the agent for its number.
func (i *interruption) hearsThatItIsOld() {
	i.t.Helper()
	agent := i.web.startAgentOffline()
	agent.waitForMessage(saysOldNumber)
	agent.stop()
}

func TestAgentThatWasRefusedStillWaitsAfterItStartsAgain(t *testing.T) {
	t.Parallel()
	for name, isRefused := range map[string]func(*interruption){
		"for its number": (*interruption).hearsThatItIsOld,
		"for its number, while it was installed": func(i *interruption) {
			if r := i.web.nori("", "agent", "install"); !strings.Contains(r.stderr, saysOldNumber) {
				i.t.Errorf("agent install printed %q, want it to say %q", r.stderr, saysOldNumber)
			}
		},
		"because its machine was removed": func(i *interruption) {
			if r := i.admin.nori("", "machine", "forget", "web", "--yes"); r.exitCode != 0 {
				i.t.Fatalf("machine forget exited with %d: %s", r.exitCode, r.stderr)
			}
			agent := i.web.startAgentOffline()
			checkRefusedMachine(i.t, agent.exitCode(), agent.stderr.String())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created, started, release := i.refusesAgent(isRefused)
			containers := i.web.containersOf(created.ID)
			i.server.stop()
			release()

			i.checkWaitsForServer(i.web.startAgentOffline(), started.ID)
			if got := i.web.containersOf(created.ID); got != containers {
				t.Errorf("the app had %d containers, want still %d", got, containers)
			}
			if record := i.web.record(started.ID); strings.Contains(record, `"outcome"`) {
				t.Errorf("the agent ended the operation:\n%s", record)
			}
		})
	}
}

func TestAgentThatWasAcceptedGoesOnWithoutTheServerAgain(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created, started, release := i.refusesAgent((*interruption).hearsThatItIsOld)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.agent = i.web.startAgent("agent")
	i.stopsBothSides()
	release()

	i.web.startAgentOffline().waitForMessage(saysGoesOn)
	i.checkEndsAlone(started.ID, created, "succeeded")
}

// Nothing on the machine says what the operation did, so it cannot go on. It must not go on
// for ever either.
func TestOperationWhoseRecordIsDamagedEndsOnceTheAgentIsAccepted(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ starts, waits bool }{
		"while the agent runs":              {},
		"while the agent waits for systemd": {waits: true},
		"before the agent starts":           {starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			i.web.failsToRunAppsWith("A=2")
			started, release := i.changesUntil("starts-held", "--variable", "A=2")
			if test.starts {
				kill(i.agent.cmd)
				<-i.agent.exited
			}
			if err := os.WriteFile(i.web.recordFile(started.ID), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			if !test.waits {
				release()
			}
			if test.starts {
				i.agent = i.web.startAgentOffline()
			}

			i.agent.waitForMessage(saysMissingOperation)
			if said := i.agent.stderr.String(); !strings.Contains(said, i.web.recordFile(started.ID)) {
				t.Errorf("the agent printed %q, want it to name the record that is damaged", said)
			}
			if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
				t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
			}
			if o := i.admin.ended(started.ID); o.Result != "abandoned" {
				t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
			}
			i.web.waitForRecord(started.ID, `"closed":true`)
			i.admin.waitForMachine("web", true)
			if test.waits {
				release()
			}
			if !test.starts {
				i.agent.waitForMessage("an operation cannot go on operation=" + started.ID)
			}
			i.admin.changed("apply", "blog/web")
			if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
				t.Errorf("after it was applied again, the app is %+v, want it to run", state)
			}
			if record := i.web.record(started.ID); strings.Contains(record, `"steps":[`) {
				t.Errorf("the agent went on with the operation without its record:\n%s", record)
			}
		})
	}
}

func TestDamagedRecordOfAnOperationThatEndedKeepsNoAgentAway(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	started := i.admin.startsApp()
	i.admin.ended(started.ID)
	i.web.waitForRecord(started.ID, `"closed":true`)
	i.agent.stop()
	if err := os.WriteFile(i.web.recordFile(started.ID), nil, 0o600); err != nil { // as a loss of power can leave it
		t.Fatal(err)
	}
	i.web.startAgent("agent")
	i.web.waitForRecord(started.ID, `"closed":true`)
}

// The server is from a backup, and does not know the change. So it closes the operation while
// the agent still carries it out.
func TestClosedOperationGivesAnAppBackWhatItHad(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.checksAppsWith("")
	created := i.admin.createdApp("blog/web", "--health-cmd", "true", "--variable", "A=1")
	i.server.stop()
	backup := t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(i.data)); err != nil {
		t.Fatal(err)
	}
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.waitForMachine("web", true)
	i.web.checksAppsWith("exit 1")
	first, release := i.changesUntil("checks-held", "--variable", "A=2")

	kill(i.server.cmd)
	<-i.server.exited
	i.admin.startServer("--data", backup, "--listen", i.server.address)
	i.agent.waitForMessage(saysOldNumber)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.waitForRecord(first.ID, `"closed":true`)
	release()
	i.web.waitForRecord(first.ID, `"outcome"`)
	checkUnitHas(t, i.web.unitOfApp(created.ID), "[Container]", `Environment="A=1"`)
	if record := i.web.record(first.ID); strings.Contains(record, `"A":"2"`) {
		t.Errorf("the agent still has what the person wrote in the change:\n%s", record)
	}
}

// The backup says that the agent looks at a job which ended long ago. The job runs again now,
// and the agent knows nothing of that.
func TestRestoredAgentLeavesALaterRunOfAJob(t *testing.T) {
	t.Parallel()
	for server, isAway := range map[string]bool{"with the server": false, "without the server": true} {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			release := i.web.holdsJobs()
			first := i.admin.startsJob()
			i.admin.waitForStep(first.ID, "running")
			backup := i.web.backUpAgent()
			i.web.endsJob(first.AppID, 0)
			i.admin.ended(first.ID)
			second := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
			i.admin.waitForStep(second.ID, "running")
			unit := i.web.unitOfApp(first.AppID)

			i.restoresAgent(backup)
			if isAway {
				i.server.stop()
				i.checkWaitsForServer(i.web.startAgentOffline(), first.ID)
			} else {
				i.web.startAgentOffline().waitForMessage(saysMissingOperation)
				if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
					t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
				}
				i.admin.waitForMachine("web", true)
				i.web.waitForRecord(first.ID, `"closed":true`)
			}
			if state := i.web.systemd().appState(appPrefix + first.AppID); state.Sub != "running" {
				t.Errorf("the service of the job is %s, want the later run to go on", state.Sub)
			}
			if got := i.web.unitOfApp(first.AppID); got != unit {
				t.Errorf("the unit of the job is\n%s\nwant the one of the later run:\n%s", got, unit)
			}
			if isAway {
				return
			}

			// The job goes on, but nobody will know how it ends.
			if o := i.admin.ended(second.ID); o.Result != "abandoned" {
				t.Errorf("the later run has %s (%s), want abandoned", o.Result, o.Reason)
			}
			checkFailureSays(t, i.admin.change("run", "blog/migrate", "--json"), "drift", "nori app apply blog/migrate")
			i.admin.changed("apply", "blog/migrate")
			now := i.admin.jobNow()
			if now.State != "unknown" {
				t.Errorf("after it was applied again, the job is %s, want unknown", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("after it was applied again, the job has the drift %+v, want none", now.Drift)
			}
			release()
			i.admin.changed("run", "blog/migrate")
			if now := i.admin.jobNow(); now.State != "finished" {
				t.Errorf("after it ran again, the job is %s, want finished", now.State)
			}
		})
	}
}

// The backup is from before the job ran, which can have done anything with its data since.
func TestRestoredAgentNeitherRunsAJobAgainNorDeletesItsData(t *testing.T) {
	t.Parallel()
	for name, sawIt := range map[string]bool{"when the server saw it run": true, "when only the machine saw it run": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			i.web.holdsJobs()
			release := i.web.holdsDownloads()
			started := readJSON[appOperation](i.admin, "app", "create", "blog/migrate", "--image", "nginx:1.29", "--job", "--no-wait",
				"--volume", "data:/data", "--secret-file", "PASSWORD:/run/password")
			i.admin.waitForStep(started.ID, "downloading")
			backup := i.web.backUpAgent()
			if sawIt {
				release()
				i.admin.waitForStep(started.ID, "running")
			}
			kill(i.server.cmd)
			<-i.server.exited
			if !sawIt {
				release()
				i.web.waitForRecord(started.ID, `"running"`)
			}
			i.web.endsJob(started.AppID, 0)
			i.web.waitForRecord(started.ID, `"outcome"`)
			containers, volumes := i.web.containersOf(started.AppID), i.web.listedVolumes()

			i.restoresAgent(backup)
			if sawIt { // so the backup can be of all that Nori keeps on the machine
				if err := os.RemoveAll(filepath.Join(i.web.home, ".local", "share", "nori-apps")); err != nil {
					t.Fatal(err)
				}
			}
			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			agent := i.web.startAgentOffline()
			waitUntil(t, "the server refuses the agent, or it goes on", func() bool {
				return agent.said(saysMissingOperation) || i.admin.operation(started.ID).EndedAt != "" || i.web.containersOf(started.AppID) > containers
			})
			if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
				t.Errorf("machine accept exited with %d: %s", r.exitCode, r.stderr)
			}
			if o := i.admin.ended(started.ID); o.Result != "abandoned" {
				t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
			}
			i.web.waitForRecord(started.ID, `"closed":true`)
			if got := i.web.containersOf(started.AppID); got != containers {
				t.Errorf("the job had %d containers, want still %d", got, containers)
			}
			if got := i.web.listedVolumes(); !slices.Equal(got, volumes) {
				t.Errorf("the machine has the volumes %v, want still %v", got, volumes)
			}
		})
	}
}
