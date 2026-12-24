package test

import (
	"slices"
	"strings"
	"testing"
)

func TestCreationWithVolumesGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for step, hold := range map[string]func(*computer) (release func()){
		"downloading": (*computer).holdsDownloads,
		"checking":    (*computer).holdsChecks,
	} {
		t.Run("while "+step, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.keepsDataIn("/data")
			release := hold(i.web)
			started := readJSON[appOperation](i.admin, "app", "create", "blog/db", "--image", "nginx", "--volume", "files:/files", "--no-wait")
			i.admin.waitForStep(started.ID, step)
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.startAgent("agent")

			if r := i.admin.nori("", "operation", "watch", started.ID); r.exitCode != 0 {
				t.Fatalf("operation watch exited with %d: %s", r.exitCode, r.stderr)
			}
			created := readJSON[app](i.admin, "app", "show", "blog/db").Volumes
			if len(created) != 2 {
				t.Fatalf("the app has the volumes %+v, want two", created)
			}
			if created[0].Name != "db-data" {
				t.Fatalf("the volume has the name %q, want db-data", created[0].Name)
			}
			if created[1].Name != "files" {
				t.Fatalf("the volume has the name %q, want files", created[1].Name)
			}
			want := []string{volumePrefix + created[0].ID, volumePrefix + created[1].ID}
			slices.Sort(want)
			if got := i.web.keptVolumes(); !slices.Equal(got, want) {
				t.Errorf("the machine has the volumes %v, want %v", got, want)
			}
		})
	}
}

func TestCreationThatFailsAfterAnInterruptionLeavesNoVolume(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.keepsDataIn("/data")
	// The agent stops after it created the volumes, and before it knows that the app
	// exists.
	release := i.web.makesSystemd("reloads-held")
	started := readJSON[appOperation](i.admin, "app", "create", "blog/db", "--image", "nginx", "--volume", "files:/files", "--no-wait")
	waitUntil(t, "the machine has the volumes", func() bool { return len(i.web.keptVolumes()) == 2 })
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.web.pullsWith("echo 'Error: the registry is gone' >&2; exit 125")
	i.web.startAgent("agent")

	if r := i.admin.nori("", "operation", "watch", started.ID); r.exitCode != exitNotDone {
		t.Fatalf("operation watch exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if left := i.web.keptVolumes(); len(left) != 0 {
		t.Errorf("the machine still has the volumes %v", left)
	}
	if left := i.admin.volumes(); len(left) != 0 {
		t.Errorf("the server still has the volumes %+v", left)
	}
}

// The folders of the image are known only to the agent until the operation ends.
func TestChangeWithVolumesGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		step   string
		fails  bool
		result string
		want   []string // the volumes of the app
	}{
		"while downloading":             {"downloading", false, "succeeded", []string{"/config web-config", "/data web-data", "/files files"}},
		"while checking":                {"checking", false, "succeeded", []string{"/config web-config", "/data web-data", "/files files"}},
		"while checking, and goes back": {"checking", true, "undone", []string{"/data web-data"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.keepsDataIn("/data")
			before := i.admin.createdApp("blog/web")
			i.web.keepsDataIn("/config", "/data")
			if test.fails {
				i.web.failsToRunAppsWith("BAD=1")
			}
			hold := i.web.holdsStarts
			if test.step == "downloading" {
				hold = i.web.holdsDownloads
			}
			release := hold()
			started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--volume", "files:/files", "--variable", "BAD=1", "--no-wait")
			if test.step == "checking" { // the machine also checks the app before it begins
				i.admin.waitForStep(started.ID, "starting")
				letsStart := release
				release = i.web.holdsChecks()
				letsStart()
			}
			i.admin.waitForStep(started.ID, test.step)
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.startAgent("agent")

			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			now := i.admin.appNow()
			if got := placed(now.Volumes); !slices.Equal(got, test.want) {
				t.Errorf("the app has the volumes %q, want %q", got, test.want)
			}
			if i := slices.Index(test.want, "/data web-data"); i >= len(now.Volumes) {
				t.Fatalf("the app has %+v, want a volume for /data", now.Volumes)
			} else if got, want := now.Volumes[i], before.Volumes[0]; got.ID != want.ID {
				t.Errorf("the app has the volume %+v for /data, want the one from before, %+v", got, want)
			}
			i.web.checkMounts(now)
			var known []string
			for _, v := range i.admin.volumes() {
				known = append(known, volumePrefix+v.ID)
			}
			slices.Sort(known)
			kept := i.web.keptVolumes()
			if len(kept) != 3 {
				t.Errorf("the machine has the volumes %q, want three", kept)
			}
			if !slices.Equal(kept, known) {
				t.Errorf("the machine has the volumes %q, want %q", kept, known)
			}
		})
	}
}

// forgetsVolume is the first half of how Podman deletes a volume, for deletesVolumesWith. The
// data goes in the second one.
const forgetsVolume = `rm "$HOME/volume-$3"; `

// waitForDeletion waits until Podman is deleting a volume and lists only so many.
func (c *computer) waitForDeletion(listed int) {
	c.t.Helper()
	waitUntil(c.t, "Podman deletes a volume", func() bool {
		isAsked := slices.ContainsFunc(c.askedOfPodman(), func(asked string) bool { return strings.HasPrefix(asked, "volume rm ") })
		return isAsked && len(c.listedVolumes()) == listed
	})
}

func TestDeletingAVolumeGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		script string
		listed int // how many volumes Podman still lists
	}{
		"before Podman deleted it":              {waitsToGoOn, 1},
		"after Podman forgot it, with its data": {forgetsVolume + waitsToGoOn, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.startsDeletion(test.script)
			i.web.waitForDeletion(test.listed)
			kill(i.agent.cmd)
			<-i.agent.exited
			i.admin.waitForMachine("web", false)
			if o := i.admin.operation(i.operation); o.Result != "unknown" {
				t.Errorf("while the machine is offline, the operation is %s, want unknown", o.Result)
			}
			i.web.deletesVolumesWith("")
			i.web.startAgent("agent")

			if r := i.admin.nori("", "operation", "watch", i.operation); r.exitCode != 0 {
				t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
			}
			if left := i.web.keptVolumes(); len(left) != 0 {
				t.Errorf("the machine still has the volumes %v", left)
			}
			if left := i.admin.volumes(); len(left) != 0 {
				t.Errorf("the server still has the volumes %+v", left)
			}
		})
	}
}

// Nobody knows whether the data is gone, so nori goes on showing the volume.
func TestVolumeStaysWhenItsDeletionIsAbandoned(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	backup := i.web.backUpAgent()
	i.startsDeletion(waitsToGoOn)
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.restoreAgent(backup)
	i.web.startAgentOffline().waitForMessage(saysMissingOperation)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}

	if o := i.admin.operation(i.operation); o.Result != "abandoned" {
		t.Errorf("the operation is %s, want abandoned", o.Result)
	}
	watched := i.admin.nori("", "operation", "watch", i.operation)
	if watched.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d: %s", watched.exitCode, exitNotDone, watched.stderr)
	}
	if want := "nori volume delete blog/data"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say %q", watched.stderr, want)
	}
	if left := i.admin.volumeNamed("blog/data"); left.ID == "" {
		t.Error("the server does not have the volume anymore")
	}
	i.web.deletesVolumesWith("")
	i.admin.waitLongerForMachine(lettingIn, "web", true)
	if r := i.admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("the second volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	if left := i.web.keptVolumes(); len(left) != 0 {
		t.Errorf("the machine still has the volumes %v", left)
	}
}

// Nobody knows whether the app has the volumes that an abandoned change gave it. So nori
// says that it used them, and the machine deletes none that it still has.
func TestVolumeOfAnAbandonedChangeIsNotDeletedWhileTheMachineHasIt(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createdApp("blog/db", "--volume", "data:/data")
	i.admin.changed("remove", "blog/db")
	i.admin.createdApp("blog/web")
	backup := i.web.backUpAgent()
	letsStart := i.web.holdsStarts()
	i.operation = readJSON[appOperation](i.admin, "app", "change", "blog/web", "--volume", "data:/data", "--no-wait").ID
	i.admin.waitForStep(i.operation, "starting")
	release := i.web.holdsChecks()
	letsStart()
	i.admin.waitForStep(i.operation, "checking") // the new container runs already
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.abandons(backup)
	if o := i.admin.operation(i.operation); o.Result != "abandoned" {
		t.Fatalf("the operation is %s, want abandoned", o.Result)
	}

	unused := i.admin.volumeNamed("blog/data")
	if len(unused.Apps) != 0 {
		t.Errorf("the volume has the apps %q, want none", unused.Apps)
	}
	if unused.LastUse == nil {
		t.Fatal("the volume has no last use")
	}
	if unused.LastUse.App != "web" {
		t.Errorf("the volume has the app %q, want web", unused.LastUse.App)
	}
	r := i.admin.deleteVolume("blog/data", "--yes", "--json")
	checkFailure(t, r, "failed", "the app blog/web still has the volume on the machine")
	if kept := i.web.keptVolumes(); !slices.Contains(kept, volumePrefix+unused.ID) {
		t.Errorf("the machine has the volumes %v, and not the one that the app has", kept)
	}

	// Once the app is applied again, the server and the machine agree.
	i.admin.changed("apply", "blog/web")
	if r := i.admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("after app apply, volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

// startsDeletion starts the operation that deletes the only volume, blog/data, in which
// Podman runs a script first.
func (i *interruption) startsDeletion(script string) {
	i.t.Helper()
	i.admin.createdApp("blog/db", "--volume", "data:/data")
	i.admin.changed("remove", "blog/db")
	i.web.deletesVolumesWith(script)
	i.operation = readJSON[appOperation](i.admin, "volume", "delete", "blog/data", "--yes", "--no-wait").ID
	i.admin.waitForStep(i.operation, "deleting")
}
