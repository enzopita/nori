package test

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAppGetsTheNewestVersionOfItsImage(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	first := admin.createdApp("blog/web", "--variable", "A=1")
	web.downloadsVersion(movedDigest, runtime.GOARCH)
	start := len(admin.auditLog())

	r := admin.change("update-image", "blog/web")
	if r.exitCode != 0 {
		t.Fatalf("app update-image exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "The app blog/web on web has the newest version of nginx:1.29 now, as its revision 2, and it is running\n"; r.stdout != want {
		t.Errorf("app update-image printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if now.State != "running" || now.Image != movedImage || now.Revision.Number != 2 || !now.Revision.Ready {
		t.Errorf("the app is %+v, want it running, with the version %s in a new revision", now, movedImage)
	}
	if now.Document.Image != "nginx:1.29" || now.Document.Variables["A"] != "1" {
		t.Errorf("the document is %+v, want the one from before, %+v", now.Document, first.Document)
	}
	if got, want := web.downloaded(), []string{"docker.io/library/nginx:1.29", "docker.io/library/nginx:1.29"}; !slices.Equal(got, want) {
		t.Errorf("Podman downloaded %v, want %v", got, want)
	}
	made := admin.operation(now.Revision.Operation)
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "update-image-app", Target: "blog/web", Operation: made.ID, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "update-image-app", Target: "blog/web", Operation: made.ID, Result: "succeeded"},
	})
	if last := admin.revisions()[1]; last.Action != "update-image" {
		t.Errorf("the revision says that it comes from %q, want update-image", last.Action)
	}
}

func TestAppThatHasTheNewestVersionOfItsImageDoesNotChange(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--variable", "A=1")
	unit := web.unitOfApp(before.ID)

	r := admin.change("update-image", "blog/web")
	if want := "The app blog/web has the newest version of nginx:1.29 already, so nothing changed\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("app update-image exited with %d and printed %q, want %q", r.exitCode, r.stdout, want)
	}
	if got := web.downloads(); got != 2 {
		t.Errorf("Podman was asked for %d images, want the one of the creation, and the newest one", got)
	}
	if now := admin.appNow(); now.State != "running" || *now.Revision != *before.Revision {
		t.Errorf("the app is %+v, want %+v", now, before)
	}
	if got := web.containersOf(before.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
	if got := web.unitOfApp(before.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
	if got := len(admin.revisions()); got != 1 {
		t.Errorf("the app has %d revisions, want 1", got)
	}
}

// The registry has another index then, as when only the version for another architecture
// changed.
func TestAnotherDigestOfTheSameImageIsNoNewVersion(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	web.hasIndex(movedDigest)
	web.downloadsVersion(movedDigest, runtime.GOARCH)

	r := admin.change("update-image", "blog/web")
	if want := "The app blog/web has the newest version of nginx:1.29 already, so nothing changed\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("app update-image exited with %d and printed %q, want %q", r.exitCode, r.stdout, want)
	}
	if now := admin.appNow(); now.Image != before.Image || *now.Revision != *before.Revision {
		t.Errorf("the app is %+v, want %+v", now, before)
	}
}

func TestStoppedAppStaysStoppedWhenItsImageIsUpdated(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	web.downloadsVersion(movedDigest, runtime.GOARCH)

	r := admin.change("update-image", "blog/web")
	if want := "The app blog/web on web has the newest version of nginx:1.29 now, as its revision 2. It is stopped, so nobody tried that revision yet\n"; r.stdout != want {
		t.Errorf("app update-image printed %q, want %q", r.stdout, want)
	}
	if now := admin.appNow(); now.State != "stopped" || now.Image != movedImage || now.Revision.Tried {
		t.Errorf("the app is %+v, want it stopped, with a revision that nobody tried", now)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before it was stopped", got)
	}
}

func TestNewestImageThatDoesNotWorkIsUndone(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	web.downloadsVersion(movedDigest, runtime.GOARCH)
	web.failsToRunAppsWith("Image=" + movedImage)

	r := admin.change("update-image", "blog/web", "--json")
	checkFailure(t, r, "undone", "the app blog/web did not become ready, so Nori went back to the revision that it had, and it runs")
	if now := admin.appNow(); now.State != "running" || now.Image != before.Image || *now.Revision != *before.Revision {
		t.Errorf("the app is %+v, want %+v", now, before)
	}
}

func TestNewestImageThatIsNotDownloadedChangesNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125")

	r := admin.change("update-image", "blog/web", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "the image docker.io/library/nginx:1.29 does not exist")
	if now := admin.appNow(); now.State != "running" || *now.Revision != *before.Revision {
		t.Errorf("the app is %+v, want %+v", now, before)
	}
}

func TestUpdatingAnImageFromAnOldRevisionIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	read := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")

	response := newTool(t, s).send(http.MethodPost, "/api/v1/projects/blog/apps/web/update-image", "Bearer "+s.token(),
		strings.NewReader(fmt.Sprintf(`{"id":%q,"revision":1}`, read.ID)))
	if response.StatusCode != http.StatusConflict {
		t.Errorf("the server answered %s, want 409", response.Status)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}
