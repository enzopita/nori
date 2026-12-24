package test

import (
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// withoutCreated returns volumes as an app has them, which does not say who created them.
func withoutCreated(volumes []placedVolume) []placedVolume {
	volumes = slices.Clone(volumes)
	for i := range volumes {
		volumes[i].Created = false
	}
	return volumes
}

func TestAppGoesBackToTheVolumesThatItHad(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	before := admin.createdApp("blog/web", "--volume", "a:/a")
	admin.changed("change", "blog/web", "--volume", "b:/a", "--volume", "mine:/data")

	r := admin.change("go-back", "blog/web", "1")
	if r.exitCode != 0 {
		t.Fatalf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the volume"; strings.Contains(r.stdout, want) {
		t.Fatalf("app go-back printed %q, want it not to say %q", r.stdout, want)
	}
	now := admin.appNow()
	if !reflect.DeepEqual(now.Volumes, before.Volumes) {
		t.Errorf("the app has the volumes %+v, want the ones of the revision 1, %+v", now.Volumes, before.Volumes)
	}
	web.checkMounts(now)
}

func TestGoingBackToAVolumeThatIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args   []string // of the app in its first revision
		volume string
		folder string
		then   []string // of a change after the volume was deleted
	}{
		"that a person chose":                   {[]string{"--volume", "a:/data"}, "a", "/data", nil},
		"whose name another one has now":        {[]string{"--volume", "a:/data"}, "a", "/data", []string{"--volume", "a:/data"}},
		"that was there because of the image":   {nil, "web-data", "/data", nil},
		"for the image, and another one is now": {nil, "web-data", "/data", []string{"--remove-volume", "/data"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.keepsDataIn("/data")
			admin.createdApp("blog/web", test.args...)
			admin.changed("change", "blog/web", "--volume", "mine:/data")
			if r := admin.deleteVolume("blog/"+test.volume, "--yes"); r.exitCode != 0 {
				t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
			}
			if test.then != nil {
				admin.changed("change", "blog/web", test.then...)
			}
			before := admin.appNow()

			r := admin.change("go-back", "blog/web", "1", "--json")
			if r.exitCode != exitFailure {
				t.Errorf("app go-back exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "cannot-go-back" {
				t.Errorf("the code is %q, want cannot-go-back", refused.Code)
			}
			if want := "the app cannot go back to its revision 1, and nothing changed: the volume " + test.volume +
				", which it had in " + test.folder + ", was deleted with its data"; refused.Error != want {
				t.Errorf("printed %q, want %q", refused.Error, want)
			}
			now := admin.appNow()
			if !reflect.DeepEqual(now.Volumes, before.Volumes) {
				t.Errorf("the app has the volumes %+v, want %+v", now.Volumes, before.Volumes)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if deleted := readJSON[revision](admin, "app", "revision", "show", "blog/web", "1").Volumes; len(deleted) != 1 {
				t.Fatalf("the revision 1 has the volumes %+v, want one", deleted)
			} else if !deleted[0].Deleted {
				t.Errorf("the revision 1 has the volume %+v, want it to be deleted", deleted[0])
			}
		})
	}
}

func TestGoingBackToAVolumeThatIsBeingDeletedIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web", "--volume", "a:/data")
	admin.changed("change", "blog/web", "--remove-volume", "/data")
	web.deletesVolumesWith(waitsToGoOn)
	deleting := readJSON[appOperation](admin, "volume", "delete", "blog/a", "--yes", "--no-wait")

	r := admin.change("go-back", "blog/web", "1", "--json")
	refused := parseFailure(t, r.stderr)
	if r.exitCode != exitConflict {
		t.Errorf("app go-back exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if refused.Code != "operation-running" {
		t.Errorf("app go-back printed the code %q, want operation-running", refused.Code)
	}
	if refused.Operation != deleting.ID {
		t.Errorf("app go-back printed the operation %q, want %q", refused.Operation, deleting.ID)
	}
	web.goesOn()
	if r := admin.nori("", "operation", "watch", deleting.ID); r.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
}

// A volume that an image once needed stays through every change, so an app can have the
// options and the image of an older revision, and more volumes.
func TestAppWithOtherVolumesIsNotLikeTheOlderRevision(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.keepsDataIn("/data")
	web.updatesTo(admin, version2)
	web.keepsDataIn() // the older version of the image has no such folder
	admin.changed("go-back", "blog/web", "1")
	if now := admin.appNow(); len(now.Volumes) != 0 {
		t.Fatalf("the app that went back has the volumes %+v, want none, as in the revision 1", now.Volumes)
	}
	admin.changed("change", "blog/web", "--variable", "A=1")
	admin.changed("change", "blog/web", "--remove-variable", "A")

	admin.changed("go-back", "blog/web", "1")
	now := admin.appNow()
	if len(now.Volumes) != 0 {
		t.Errorf("the app has the volumes %+v, want none", now.Volumes)
	}
	if now.Revision.Number != 6 {
		t.Errorf("the app has the revision %d, want 6", now.Revision.Number)
	}
	web.checkMounts(now)
}

func TestUpdatedImageKeepsTheVolumes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	before := admin.createdApp("blog/web", "--volume", "a:/a")
	web.keepsDataIn("/data", "/new")
	web.downloadsVersion(movedDigest, runtime.GOARCH)

	r := admin.change("update-image", "blog/web")
	if want := "The app blog/web on web has the newest version of nginx:1.29 now, as its revision 2, and it is running\n" +
		"Created the volume web-new for /new, where the image keeps data\n"; r.stdout != want {
		t.Errorf("app update-image printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if got, want := placed(now.Volumes), []string{"/a a", "/data web-data", "/new web-new"}; !slices.Equal(got, want) {
		t.Fatalf("the app has the volumes %q, want %q", got, want)
	}
	if !reflect.DeepEqual(now.Volumes[:2], before.Volumes) {
		t.Errorf("the app has the volumes %+v, want the same ones as before and another one, %+v", now.Volumes, before.Volumes)
	}
	web.checkMounts(now)
}

func TestVolumesOfRevisionsAreShown(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	first := admin.createdApp("blog/web", "--volume", "a:/a")
	admin.changed("change", "blog/web", "--volume", "mine:/data", "--remove-volume", "/a")
	second := admin.appNow()

	var volumes []placedVolume
	for _, v := range readJSON[revision](admin, "app", "revision", "show", "blog/web", "1").Volumes {
		if v.Deleted {
			t.Errorf("the revision says that the volume %+v was deleted", v)
		}
		volumes = append(volumes, v.placedVolume)
	}
	if !reflect.DeepEqual(volumes, withoutCreated(first.Volumes)) {
		t.Errorf("the revision 1 has the volumes %+v, want %+v", volumes, first.Volumes)
	}
	if r := admin.nori("", "app", "revision", "show", "blog/web", "1"); !strings.Contains(r.stdout, "\nVolumes:\n  a:/a\n  web-data:/data\n") {
		t.Errorf("app revision show printed\n%s\nwant its volumes", r.stdout)
	}

	a, ofImage, mine := first.Volumes[0], first.Volumes[1], second.Volumes[0]
	compared := admin.nori("", "app", "revision", "compare", "blog/web", "1", "2")
	want := "- volume in /a: a (" + a.ID + ")\n" +
		"- volume in /data: web-data (" + ofImage.ID + ")\n+ volume in /data: mine (" + mine.ID + ")\n"
	if compared.stdout != want {
		t.Errorf("app revision compare printed\n%s\nwant\n%s", compared.stdout, want)
	}
	differences := readJSON[struct {
		Differences []difference `json:"differences"`
	}](admin, "app", "revision", "compare", "blog/web", "1", "2").Differences
	fields := make([]string, 0, len(differences))
	for _, d := range differences {
		fields = append(fields, d.Field)
	}
	if want := []string{"document.volumes", "volumes./a", "volumes./data"}; !slices.Equal(fields, want) {
		t.Errorf("the differences are in the fields %q, want %q", fields, want)
	}
}
