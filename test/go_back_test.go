package test

import (
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// saysWhatGoesBack is what going back does to an app, also when nobody asked for it.
const saysWhatGoesBack = "Going back restores the configuration and image using current secret values. It never restores data"

// leftTheData is what nori app go-back says once it worked.
const leftTheData = "Nori restored the configuration and image using current secret values. It left the data as it was.\n"

// movedDigest is of another version of an image than digestOfImage.
const movedDigest = "sha256:bb0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"

func TestAppGoesBackToAnOlderRevision(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	first := admin.createdApp("blog/web", "--variable", "A=1")
	web.downloadsVersion(movedDigest, runtime.GOARCH)
	admin.changed("change", "blog/web", "--image", "nginx:1.30", "--variable", "A=2")
	start := len(admin.auditLog())

	r := admin.change("go-back", "blog/web", "1")
	if r.exitCode != 0 {
		t.Fatalf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "The app blog/web on web went back to its revision 1, which is now also its revision 3, and it is running\n" + leftTheData; r.stdout != want {
		t.Errorf("app go-back printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Revision.Number != 3 {
		t.Errorf("the app has the revision %d, want 3", now.Revision.Number)
	}
	if !now.Revision.Ready {
		t.Error("the revision of the app is not ready")
	}
	if now.Image != first.Image {
		t.Errorf("the app has the image %s, want the version that the revision 1 had, %s", now.Image, first.Image)
	}
	if now.Document.Image != "nginx:1.29" {
		t.Errorf("the document has the image %s, want nginx:1.29", now.Document.Image)
	}
	if want := map[string]string{"A": "1"}; !maps.Equal(now.Document.Variables, want) {
		t.Errorf("the document has the variables %v, want %v", now.Document.Variables, want)
	}
	if unit := web.unitOfApp(first.ID); !strings.Contains(unit, "\nImage="+first.Image+"\n") {
		t.Errorf("the machine has the unit\n%s\nwant the image %s", unit, first.Image)
	}
	if got := web.containersOf(first.ID); got != 3 {
		t.Errorf("the app had %d containers, want one for each revision", got)
	}
	made := admin.operation(now.Revision.Operation)
	if made.Action != "go-back" {
		t.Errorf("the action is %q, want go-back", made.Action)
	}
	if made.BackTo != 1 {
		t.Errorf("the operation goes back to the revision %d, want 1", made.BackTo)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "go-back-app", Target: "blog/web", Operation: made.ID, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "go-back-app", Target: "blog/web", Operation: made.ID, Result: "succeeded"},
	})
}

func TestAppGoesBackToWhatWasImported(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.importsBlog("services: {web: {image: 'nginx:1.29', environment: {A: '1'}}}")
	admin.changed("change", "blog/web", "--variable", "A=2")

	admin.changed("go-back", "blog/web", "1")
	now := admin.appNow()
	if now.Revision.Number != 3 {
		t.Errorf("the app has the revision %d, want 3", now.Revision.Number)
	}
	if !maps.Equal(now.Document.Variables, map[string]string{"A": "1"}) {
		t.Errorf("the app has the variables %v, want the ones that were imported", now.Document.Variables)
	}
}

func TestAppThatDoesNotWorkWithAnOlderRevisionIsAsItWas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web", "--variable", "OLD=1")
	admin.changed("change", "blog/web", "--remove-variable", "OLD")
	before := admin.appNow()
	web.failsToRunAppsWith("OLD=1")

	r := admin.change("go-back", "blog/web", "1", "--json")
	checkFailure(t, r, "undone", "the app blog/web did not become ready, so Nori went back to the revision that it had, and it runs")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
}

func TestStoppedAppStaysStoppedWhenItGoesBack(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	admin.changed("stop", "blog/web")

	r := admin.change("go-back", "blog/web", "1")
	if want := "The app blog/web on web went back to its revision 1, which is now also its revision 3. It is stopped, so nobody tried that revision yet\n" + leftTheData; r.stdout != want {
		t.Errorf("app go-back printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	if now.Revision.Number != 3 {
		t.Errorf("the app has the revision %d, want 3", now.Revision.Number)
	}
	if now.Revision.Tried {
		t.Error("someone tried the revision of the app")
	}
	if got := web.containersOf(created.ID); got != 2 {
		t.Errorf("the app had %d containers, want the ones from before it was stopped", got)
	}
}

func TestGoingBackToWhatTheAppIsChangesNothing(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	admin.changed("change", "blog/web", "--remove-variable", "A")
	for _, number := range []string{"3", "1"} { //nolint:paralleltest // the cases share a server
		t.Run("to the revision "+number, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.change("go-back", "blog/web", number)
			if r.exitCode != 0 {
				t.Errorf("app go-back exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := fmt.Sprintf("The app blog/web is as its revision %s already, so nothing changed\n", number); r.stdout != want {
				t.Errorf("app go-back printed %q, want %q", r.stdout, want)
			}
		})
	}
	if now := admin.appNow(); now.Revision.Number != 3 {
		t.Errorf("the app is at the revision %d, want still 3", now.Revision.Number)
	}
	if got := web.containersOf(created.ID); got != 3 {
		t.Errorf("the app had %d containers, want 3", got)
	}
}

func TestGoingBackIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks         func(t *testing.T, data string)
		revision, code string
		says           string
		exitCode       int
	}{
		"to a revision that the app does not have": {
			nil, "7", "revision-not-found", "the app has no revision with this number", exitFailure,
		},
		"to a revision with a configuration that Nori does not accept anymore": {
			func(t *testing.T, data string) {
				t.Helper()
				changeData(t, data, `UPDATE documents SET content = '{"image":"NGINX"}' WHERE id = (SELECT document_id FROM revisions WHERE number = 1)`)
			},
			"1", "cannot-go-back", "the app cannot go back to its revision 1, and nothing changed: image: it is not the name of an image", exitFailure,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, _ := startServerWithMachine(t)
			admin.createdApp("blog/web")
			admin.changed("change", "blog/web", "--variable", "A=1")
			before := admin.appNow()
			if test.breaks != nil {
				test.breaks(t, filepath.Join(admin.home, ".local", "share", "nori"))
			}
			r := admin.change("go-back", "blog/web", test.revision, "--json")
			if r.exitCode != test.exitCode {
				t.Errorf("app go-back exited with %d, want %d", r.exitCode, test.exitCode)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != test.code {
				t.Errorf("the code is %q, want %q", refused.Code, test.code)
			}
			if !strings.Contains(refused.Error, test.says) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.says)
			}
			now := admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
		})
	}
}

func TestGoingBackFromAnOldRevisionIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	read := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	before := admin.appNow()

	response := newTool(t, s).send(http.MethodPost, "/api/v1/projects/blog/apps/web/go-back", "Bearer "+s.token(),
		strings.NewReader(fmt.Sprintf(`{"id":%q,"revision":1,"back_to":1}`, read.ID)))
	if response.StatusCode != http.StatusConflict {
		t.Errorf("the server answered %s, want 409", response.Status)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if now := admin.appNow(); *now.Revision != *before.Revision {
		t.Errorf("the app is at %+v, want %+v", now.Revision, before.Revision)
	}
}

func TestGoingBackNeedsTheNumberOfARevision(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	codes := map[string]string{}
	for _, number := range []string{"0", "-1", "first", "nginx:1.29"} {
		codes[number] = parseFailure(t, admin.nori("", "app", "go-back", "blog/web", "--json", "--", number).stderr).Code
	}
	if got := slices.Compact(slices.Sorted(maps.Values(codes))); !slices.Equal(got, []string{"invalid-command"}) {
		t.Errorf("the codes are %v, want invalid-command for each one", codes)
	}
}
