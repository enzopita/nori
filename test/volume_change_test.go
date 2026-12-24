package test

import (
	"slices"
	"strings"
	"testing"
)

// placed says which volume is in each folder of an app, such as "/data db-data", in
// the order of the folders.
func placed(volumes []placedVolume) []string {
	var texts []string
	for _, v := range volumes {
		texts = append(texts, v.Folder+" "+v.Name)
	}
	return texts
}

// checkMounts checks that the unit of an app has the volumes that the server says, and
// no others.
func (c *computer) checkMounts(of app) {
	c.t.Helper()
	var mounted, want []string
	for line := range strings.Lines(c.unitOfApp(of.ID)) {
		if mount, found := strings.CutPrefix(strings.TrimSpace(line), "Volume="); found {
			mounted = append(mounted, mount)
		}
	}
	for _, v := range of.Volumes {
		want = append(want, volumePrefix+v.ID+":"+v.Folder)
	}
	slices.Sort(mounted)
	slices.Sort(want)
	if !slices.Equal(mounted, want) {
		c.t.Errorf("the unit has the volumes %v, want %v", mounted, want)
	}
}

func TestChangeGivesAndTakesVolumes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--volume", "a:/a", "--volume", "b:/b", "--volume", "kept:/kept")

	r := admin.change("change", "blog/web", "--volume", "c:/b", "--volume", "a:/again", "--remove-volume", "/a")
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Changed the app blog/web on web to the revision 2, and it is running\nCreated the volume c for /b\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if got, want := placed(now.Volumes), []string{"/again a", "/b c", "/kept kept"}; !slices.Equal(got, want) {
		t.Errorf("the app has the volumes %q, want %q", got, want)
	}
	if now.Volumes[0].ID != before.Volumes[0].ID {
		t.Errorf("the volume has the ID %s, want %s", now.Volumes[0].ID, before.Volumes[0].ID)
	}
	if now.Volumes[2].ID != before.Volumes[2].ID {
		t.Errorf("the volume has the ID %s, want %s", now.Volumes[2].ID, before.Volumes[2].ID)
	}
	web.checkMounts(now)
	unused := admin.volumeNamed("blog/b")
	if len(unused.Apps) != 0 {
		t.Errorf("the volume that the app lost has the apps %q, want none", unused.Apps)
	}
	if unused.LastUse == nil {
		t.Fatal("the volume that the app lost has no last use")
	}
	if unused.LastUse.App != "web" {
		t.Errorf("the volume that the app lost has the app %q, want web", unused.LastUse.App)
	}
	if kept := web.keptVolumes(); len(kept) != 4 {
		t.Errorf("the machine has the volumes %v, want a, b, c and kept", kept)
	}
}

func TestVolumeThatAnAppDoesNotHaveIsNotTaken(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", "--volume", "data:/data")
	r := admin.change("change", "blog/web", "--remove-volume", "/other", "--json")
	if want := `"invalid-command"`; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if want := "--remove-volume names a folder where the document of the app has no volume"; !strings.Contains(parseFailure(t, r.stderr).Error, want) {
		t.Errorf("the error is %q, want it to say %q", parseFailure(t, r.stderr).Error, want)
	}
	if now := admin.appNow(); now.Revision.Number != 1 {
		t.Errorf("the app has the revision %d, want the first one", now.Revision.Number)
	}
}

// Nobody mentioned the volume, so nobody can be expected to ask for it again.
func TestVolumeForTheImageStaysThroughEveryChange(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	conf := admin.personFile("app.conf", "a", 0o600)
	first := admin.createdApp("blog/web", "--volume", "files:/files").Volumes
	if got, want := placed(first), []string{"/data web-data", "/files files"}; !slices.Equal(got, want) {
		t.Fatalf("the app has the volumes %q, want %q", got, want)
	}
	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		name    string
		folders []string // where the image keeps data from then on
		args    []string
		want    []string
	}{
		{"another variable", []string{"/data"}, []string{"--variable", "A=1"}, []string{"/data web-data", "/files files"}},
		{"a new version of the image", []string{"/data"}, []string{"--image", "nginx:1.30"}, []string{"/data web-data", "/files files"}},
		{"an image that keeps no data", nil, []string{"--image", "caddy"}, []string{"/data web-data", "/files files"}},
		{"a volume in its place", nil, []string{"--volume", "mine:/data"}, []string{"/data mine", "/files files"}},
		{"nothing in its place anymore", nil, []string{"--remove-volume", "/data"}, []string{"/data web-data", "/files files"}},
		{"a folder in memory in its place", []string{"/data"}, []string{"--tmpfs", "/data"}, []string{"/files files"}},
		{"nothing in memory anymore", []string{"/data"}, []string{"--remove-tmpfs", "/data"}, []string{"/data web-data", "/files files"}},
		{"a config file in its place", []string{"/data"}, []string{"--file", conf + ":/data"}, []string{"/files files"}},
		{"no config file anymore", []string{"/data"}, []string{"--remove-file", "/data"}, []string{"/data web-data", "/files files"}},
	} {
		t.Run(step.name, func(t *testing.T) {
			admin := admin.in(t)
			web := web.in(t)
			web.keepsDataIn(step.folders...)
			admin.changed("change", "blog/web", step.args...)
			now := admin.appNow()
			if got := placed(now.Volumes); !slices.Equal(got, step.want) {
				t.Errorf("the app has the volumes %q, want %q", got, step.want)
			}
			if now.Volumes[0].Name == "web-data" {
				if now.Volumes[0].ID != first[0].ID {
					t.Errorf("the app has %+v, want the volume from before, %+v", now.Volumes[0], first[0])
				}
				if !now.Volumes[0].FromImage {
					t.Errorf("the volume %+v is not from the image", now.Volumes[0])
				}
			}
			web.checkMounts(now)
		})
	}
	if kept := web.keptVolumes(); len(kept) != 3 {
		t.Errorf("the machine has the volumes %v, want only web-data, files and mine", kept)
	}
}

func TestNewImageGetsAVolumeForEachFolderWhereItKeepsData(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web", "--volume", "data:/data")
	web.keepsDataIn("/data", "/config")

	r := admin.change("change", "blog/web", "--image", "caddy")
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "\nCreated the volume web-config for /config, where the image keeps data\n"; !strings.HasSuffix(r.stdout, "it is running"+want) {
		t.Errorf("app change printed %q, want it to end with %q", r.stdout, want)
	}
	now := admin.appNow()
	if got, want := placed(now.Volumes), []string{"/config web-config", "/data data"}; !slices.Equal(got, want) {
		t.Errorf("the app has the volumes %q, want %q", got, want)
	}
	web.checkMounts(now)
}

func TestFolderWhoseVolumeWasDeletedGetsAnotherOne(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	first := admin.createdApp("blog/web").Volumes[0]
	admin.changed("change", "blog/web", "--volume", "mine:/data")
	if r := admin.deleteVolume("blog/web-data", "--yes"); r.exitCode != 0 {
		t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.changed("change", "blog/web", "--remove-volume", "/data")
	now := admin.appNow()
	if got, want := placed(now.Volumes), []string{"/data web-data"}; !slices.Equal(got, want) {
		t.Fatalf("the app has the volumes %q, want %q", got, want)
	}
	if now.Volumes[0].ID == first.ID {
		t.Error("the app has the volume that was deleted")
	}
	web.checkMounts(now)
}

// The app that did not become ready may have written something in them.
func TestChangeThatDoesNotWorkKeepsItsNewVolumes(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		fails  func(web *computer)
		result string
	}{
		"and goes back":      {func(web *computer) { web.failsToRunAppsWith("BAD=1") }, "undone"},
		"and cannot go back": {(*computer).failsToRunApps, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/db", "--volume", "shared:/data")
			admin.changed("remove", "blog/db")
			web.keepsDataIn("/data")
			before := admin.createdApp("blog/web", "--volume", "files:/files")
			web.keepsDataIn("/data", "/config")
			test.fails(web)

			r := admin.change("change", "blog/web", "--image", "caddy", "--variable", "BAD=1", "--volume", "more:/more", "--volume", "shared:/shared")
			if r.exitCode != exitNotDone {
				t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
			for _, want := range []string{"Created the volume web-config for /config, where the image keeps data\n", "Created the volume more for /more\n"} {
				if !strings.Contains(r.stderr, want) {
					t.Errorf("printed %q, want it to say %q", r.stderr, want)
				}
			}
			now := admin.appNow()
			if got, want := placed(now.Volumes), []string{"/data web-data", "/files files"}; !slices.Equal(got, want) {
				t.Errorf("the app has %q, want %q", got, want)
			}
			if !slices.Equal(now.Volumes, before.Volumes) {
				t.Errorf("the app has the volumes %+v, want %+v", now.Volumes, before.Volumes)
			}
			web.checkMounts(now)
			for _, name := range []string{"more", "web-config", "shared"} { // db had the last one before
				unused := admin.volumeNamed("blog/" + name)
				if len(unused.Apps) != 0 {
					t.Errorf("the volume %s has the apps %q, want none", name, unused.Apps)
				}
				if unused.LastUse == nil {
					t.Fatalf("the volume %s has no last use", name)
				}
				if unused.LastUse.App != "web" {
					t.Errorf("the volume %s has the app %q, want web", name, unused.LastUse.App)
				}
				if !slices.Contains(web.keptVolumes(), volumePrefix+unused.ID) {
					t.Errorf("the machine has the volumes %v, and not %s", web.keptVolumes(), name)
				}
				if r := admin.deleteVolume("blog/"+name, "--yes"); r.exitCode != 0 {
					t.Errorf("volume delete exited with %d: %s", r.exitCode, r.stderr)
				}
			}
			if kept := web.keptVolumes(); len(kept) != 2 {
				t.Errorf("the machine has the volumes %v, want only the ones of the app", kept)
			}
		})
	}
}

func TestChangeThatFailsBeforeItStopsTheAppLeavesNoVolume(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(web *computer, lost volume){
		"because the image does not exist": func(web *computer, _ volume) { web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125") },
		"because the machine lost a volume": func(web *computer, lost volume) {
			web.losesVolume(lost.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, _ := startServerWithUnusedVolume(t)
			before := admin.appNow()
			web.keepsDataIn("/config")
			breaks(web, admin.volumeNamed("blog/data"))
			kept := web.keptVolumes()

			r := admin.change("change", "blog/web", "--image", "caddy", "--volume", "more:/a", "--volume", "data:/b", "--json")
			checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was")
			if got := web.keptVolumes(); !slices.Equal(got, kept) {
				t.Errorf("the machine has the volumes %v, want only the ones from before, %v", got, kept)
			}
			if left := admin.volumes(); len(left) != 2 {
				t.Errorf("the server has the volumes %+v, want only data and pages", left)
			}
			if unused := admin.volumeNamed("blog/data"); unused.LastUse == nil {
				t.Fatalf("the volume data is %+v, want the last app that used it", unused)
			} else if got, want := unused.LastUse.App, "db"; got != want {
				t.Errorf("the last app that used the volume data is %s, want %s", got, want)
			}
			now := admin.appNow()
			if !slices.Equal(now.Volumes, before.Volumes) {
				t.Errorf("the app has the volumes %+v, want %+v", now.Volumes, before.Volumes)
			}
			web.checkMounts(now)
		})
	}
}

func TestAppThatStaysAtARevisionThatFailedHasItsVolumes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.keepsDataIn("/config")
	web.failsToRunAppsWith("BAD=1")

	r := admin.change("change", "blog/web", "--variable", "BAD=1", "--volume", "more:/more", "--stay-after-failure")
	if want := "Created the volume web-config for /config, where the image keeps data\nCreated the volume more for /more\n"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	now := admin.appNow()
	if got, want := placed(now.Volumes), []string{"/config web-config", "/more more"}; !slices.Equal(got, want) {
		t.Errorf("the app has the volumes %q, want %q", got, want)
	}
	web.checkMounts(now)
}

func TestChangeWaitsForNoVolumeThatIsBeingDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--volume", "mine:/data")
	web.deletesVolumesWith(waitsToGoOn)
	deleting := readJSON[appOperation](admin, "volume", "delete", "blog/web-data", "--yes", "--no-wait")

	// The app would get the volume again, because its image keeps data in the folder.
	r := admin.change("change", "blog/web", "--remove-volume", "/data", "--json")
	refused := parseFailure(t, r.stderr)
	if r.exitCode != exitConflict {
		t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if refused.Code != "operation-running" {
		t.Errorf("app change printed the code %q, want operation-running", refused.Code)
	}
	if refused.Operation != deleting.ID {
		t.Errorf("app change printed the operation %q, want %q", refused.Operation, deleting.ID)
	}
	web.goesOn()
	if r := admin.nori("", "operation", "watch", deleting.ID); r.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
}
