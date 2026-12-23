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
	if now.Volumes[0].ID != before.Volumes[0].ID || now.Volumes[2].ID != before.Volumes[2].ID {
		t.Errorf("the app has %+v, want the same volumes a and kept as in %+v", now.Volumes, before.Volumes)
	}
	web.checkMounts(now)
	if unused := admin.volumeNamed("blog/b"); len(unused.Apps) != 0 || unused.LastUse == nil || unused.LastUse.App != "web" {
		t.Errorf("the volume that the app lost is %+v, want it without an app, and used by web last", unused)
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
	if want := `the app has no volume of its document in "/other"`; !strings.Contains(r.stderr, `"invalid-command"`) || !strings.Contains(parseFailure(t, r.stderr).Error, want) {
		t.Errorf("printed %q, want invalid-command, saying %q", r.stderr, want)
	}
	if now := admin.appNow(); now.Revision.Number != 1 {
		t.Errorf("the app has the revision %d, want the first one", now.Revision.Number)
	}
}
