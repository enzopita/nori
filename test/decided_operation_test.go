package test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// losesOutcome lets an operation end that waits until release, and kills the agent. The
// record then is as it was right before the agent wrote how the operation ended, which is
// the last thing that it does, and the server knows nothing of it.
func (i *interruption) losesOutcome(id string, release func()) {
	i.t.Helper()
	kill(i.server.cmd)
	<-i.server.exited
	release()
	i.web.waitForRecord(id, `"outcome"`)
	kill(i.agent.cmd)
	<-i.agent.exited
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(i.web.record(id)), &record); err != nil {
		i.t.Fatal(err)
	}
	delete(record, "outcome")
	changed, err := json.Marshal(record)
	if err != nil {
		i.t.Fatal(err)
	}
	if err := os.WriteFile(i.web.recordFile(id), changed, 0o600); err != nil {
		i.t.Fatal(err)
	}
}

// The app became ready, and the agent already deleted what only the revision from before
// needs. That the app fails later is not because of the operation.
func TestAppThatBecameReadyIsNotJudgedAgain(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "start", "restart", "change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.checksAppsWith("")
			configuration := []string{"--health-cmd", "true", "--variable", "A=\uffff"} // which needs a secret
			args := []string{"app", action, "blog/web", "--no-wait"}
			switch action {
			case "create":
				args = append(append(args, "--image", "nginx:1.29"), configuration...)
			case "change":
				i.admin.createdApp("blog/web", configuration...)
				args = append(args, "--variable", "A=\uffff2")
			default:
				i.admin.createdApp("blog/web", configuration...)
			}
			if action == "start" {
				i.admin.changed("stop", "blog/web")
			}
			release := i.web.holdsStarts()
			started := readJSON[appOperation](i.admin, args...)
			waitUntil(t, "systemd is asked to start the app", func() bool { return i.web.systemd().makesWait("starts-held") })
			i.losesOutcome(started.ID, release)
			unit, containers, secrets := i.web.unitOfApp(started.AppID), i.web.containersOf(started.AppID), i.web.secretsOfPodman()

			i.web.checksAppsWith("exit 1")
			i.web.changesMade(started.ID, "tried", time.Now().Add(-time.Hour).Format(time.RFC3339Nano))
			i.web.startAgent("agent")
			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.unitOfApp(started.AppID); got != unit {
				t.Errorf("the unit of the app is\n%s\nwant still the one with which it became ready:\n%s", got, unit)
			}
			if got := i.web.containersOf(started.AppID); got != containers {
				t.Errorf("the app had %d containers, want still %d", got, containers)
			}
			if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
				t.Errorf("the machine has the secrets %v, want still %v", got, secrets)
			}
			if state := i.web.systemd().appState(appPrefix + started.AppID); state.Active != "active" {
				t.Errorf("the app is %+v, want it to run", state)
			}
		})
	}
}

// Nothing runs an app that is stopped or a job because of its change, which is done once
// the unit is there. The machine cannot write a unit when the agent is back.
func TestChangeThatRunsNothingIsNotUndoneOnceItIsDone(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]string{"stopped app": nil, "job": {"--job"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", append(options, "--variable", "A=\uffff")...) // which needs a secret
			if options == nil {
				i.admin.changed("stop", "blog/web")
			}
			release := i.web.makesSystemd("reloads-held")
			started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--no-wait", "--variable", "A=\uffff2")
			waitUntil(t, "systemd is asked to read the unit", func() bool { return i.web.systemd().makesWait("reloads-held") })
			i.losesOutcome(started.ID, release)
			unit, secrets := i.web.unitOfApp(created.ID), i.web.secretsOfPodman()

			if err := os.Chmod(i.web.systemd().quadlets(), 0o500); err != nil {
				t.Fatal(err)
			}
			i.web.startAgent("agent")
			if o := i.admin.ended(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.unitOfApp(created.ID); got != unit {
				t.Errorf("the unit of the app is\n%s\nwant still the one of the change:\n%s", got, unit)
			}
			if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
				t.Errorf("the machine has the secrets %v, want still %v", got, secrets)
			}
			if err := os.Chmod(i.web.systemd().quadlets(), 0o700); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The job has what the run gave it, and the value from before is gone, when something kills
// the agent. The machine cannot write a unit when the agent is back.
func TestRunKeepsWhatItGaveItsJob(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	job := i.admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
	i.replacesSecretOfRunningJob(job.ID)
	i.web.keepsFile("rm-secret-held", "")
	started := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
	waitUntil(t, "the value from before is gone", func() bool {
		_, err := os.Stat(filepath.Join(i.web.home, "rm-secret-waits"))
		return err == nil
	})
	kill(i.agent.cmd)
	<-i.agent.exited
	unit, secrets := i.web.unitOfApp(job.ID), i.web.secretsOfPodman()

	if err := errors.Join(os.Remove(filepath.Join(i.web.home, "rm-secret-held")), os.Chmod(i.web.systemd().quadlets(), 0o500)); err != nil {
		t.Fatal(err)
	}
	i.web.startAgent("agent")
	if o := i.admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if got := i.web.unitOfApp(job.ID); got != unit {
		t.Errorf("the unit of the job is\n%s\nwant still the one of the run:\n%s", got, unit)
	}
	if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
		t.Errorf("the machine has the secrets %v, want still %v", got, secrets)
	}
	if err := os.Chmod(i.web.systemd().quadlets(), 0o700); err != nil {
		t.Fatal(err)
	}
}
