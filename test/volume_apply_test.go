package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestApplyingAgainKeepsTheVolumesOfAnApp(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	created := admin.createdApp("blog/web", "--volume", "files:/files")
	unit, kept := web.unitOfApp(created.ID), web.keptVolumes()

	web.editsUnit(created.ID, ":/files", ":/other")
	drift := admin.appNow().Drift
	if len(drift) != 1 || !slices.Equal(drift[0].Options, []string{"Volume"}) {
		t.Fatalf("the app has the drift %+v, want its volumes in the unit", drift)
	}
	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	if !slices.Equal(now.Volumes, created.Volumes) {
		t.Errorf("the app has the volumes %+v, want %+v", now.Volumes, created.Volumes)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
	if got := web.keptVolumes(); !slices.Equal(got, kept) {
		t.Errorf("the machine has the volumes %v, want %v", got, kept)
	}
}

// An empty volume in the place of one that is gone would look as if the data was lost.
func TestApplyingAgainDoesNotReplaceAVolumeThatIsGone(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--volume", "files:/files")
	volume, containers, unit := volumePrefix+created.Volumes[0].ID, web.containersOf(created.ID), web.unitOfApp(created.ID)
	if err := os.Remove(filepath.Join(web.home, "volume-"+volume)); err != nil {
		t.Fatal(err)
	}
	r := admin.change("apply", "blog/web")
	if want := "the machine does not have the volume " + volume; r.exitCode != exitNotDone || !strings.Contains(r.stderr, want) {
		t.Errorf("app apply exited with %d and printed %q, want %d and %q", r.exitCode, r.stderr, exitNotDone, want)
	}
	if kept := web.keptVolumes(); len(kept) != 0 {
		t.Errorf("the machine has the volumes %v, want none", kept)
	}
	if got := web.containersOf(created.ID); got != containers {
		t.Errorf("the app got %d new containers, want none", got-containers)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
}

// The server never heard which folders the image keeps data in, so the volume was in no
// list, with what the app wrote there.
func TestAppWhoseCreationWasAbandonedKeepsItsDataOnceItIsAppliedAgain(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.keepsDataIn("/data")
	backup := i.web.backUpAgent()
	release := i.web.holdsChecks()
	i.operation = i.admin.startsApp().ID
	i.admin.waitForStep(i.operation, "checking")
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.abandons(backup)
	kept := i.web.keptVolumes()
	if len(kept) != 1 {
		t.Fatalf("the machine has the volumes %v, want the one for the image", kept)
	}
	if known := i.admin.volumes(); len(known) != 0 {
		t.Fatalf("the server has the volumes %+v, want none yet", known)
	}

	i.admin.changed("apply", "blog/web")
	now := i.admin.appNow()
	if got, want := placed(now.Volumes), []string{"/data web-data"}; !slices.Equal(got, want) {
		t.Fatalf("the app has the volumes %q, want %q", got, want)
	}
	if got := i.web.keptVolumes(); !slices.Equal(got, kept) || kept[0] != volumePrefix+now.Volumes[0].ID {
		t.Errorf("the machine has the volumes %v, and the app %+v, want both to be %v", got, now.Volumes, kept)
	}
	i.web.checkMounts(now)
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	if v := i.admin.volumeNamed("blog/web-data"); !slices.Equal(v.Apps, []string{"web"}) {
		t.Errorf("the volume is %+v, want the app web to use it", v)
	}
}
