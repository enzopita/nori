package test

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Digests of four versions of an image, in the order in which its tag has them.
const (
	version1 = digestOfImage
	version2 = movedDigest
	version3 = "sha256:cc0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"
	version4 = "sha256:dd0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"
)

// updatesTo gives the app blog/web the version of its image that its tag has from now on.
func (c *computer) updatesTo(admin *computer, digest string) {
	c.t.Helper()
	c.downloadsVersion(digest, runtime.GOARCH)
	admin.changed("update-image", "blog/web")
}

// waitForImages waits until Podman has only these versions of an image, among all that a
// test uses. Nori deletes what nothing needs right after an operation.
func (c *computer) waitForImages(want ...string) {
	c.t.Helper()
	waitUntil(c.t, "the machine has only the images "+strings.Join(want, ", "), func() bool {
		return !slices.ContainsFunc([]string{version1, version2, version3, version4}, func(digest string) bool {
			return c.hasImage(digest) != slices.Contains(want, digest)
		})
	})
}

func TestMachineKeepsTheImagesOfTheCurrentAndOfThePreviousRevision(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.waitForImages(version1, version2)
	web.updatesTo(admin, version3)
	web.waitForImages(version2, version3)

	admin.changed("change", "blog/web", "--variable", "A=1") // with the image that it has
	web.waitForImages(version3)
}

func TestGoingBackOnceNeedsNoRegistry(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.waitForImages(version1, version2)
	web.pullsWith("echo 'Error: connection refused' >&2; exit 125")
	asked := web.downloads()

	r := admin.change("go-back", "blog/web", "1")
	if r.exitCode != 0 {
		t.Fatalf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if strings.Contains(r.stderr, "Downloading") {
		t.Errorf("app go-back showed the progress %q, and nothing was downloaded", r.stderr)
	}
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image != created.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
	}
	if got := web.downloads(); got != asked {
		t.Errorf("Podman was asked for %d images to go back, want none", got-asked)
	}
	admin.changed("go-back", "blog/web", "2") // which is the previous one now
	shown := admin.appNow()
	if shown.State != "running" {
		t.Errorf("the app is %s, want running", shown.State)
	}
	if shown.Image != movedImage {
		t.Errorf("the app has the image %s, want %s", shown.Image, movedImage)
	}
}

func TestAppliedAppKeepsTheImageThatItCanGoBackTo(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")

	admin.changed("apply", "blog/web")
	if now := admin.appNow().Image; now != movedImage {
		t.Errorf("the app has the image %s, want %s as before", now, movedImage)
	}
	admin.createdApp("blog/other", "--image", "nginx:1.30") // after which Nori deletes what nothing needs
	web.waitForImages(version1, version2)
	web.pullsWith("echo 'Error: connection refused' >&2; exit 125")
	admin.changed("go-back", "blog/web", "1")
}

func TestAppWhoseUnitIsGoneKeepsItsImages(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.deletesUnit(created.ID)

	web.downloadsVersion(version3, runtime.GOARCH)
	admin.createdApp("blog/other")
	admin.changed("remove", "blog/other")
	web.waitForImages(version1, version2) // without the one of the other app, so Nori deleted what nothing needs
	web.pullsWith(noRegistry)
	admin.changed("apply", "blog/web")
	admin.changed("go-back", "blog/web", "1")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image != created.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
	}
}

// Then nothing says which images the app needs, so Nori deletes none until it knows again.
func TestNoImageIsDeletedWhileNobodyKnowsWhichOnesAnAppNeeds(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	i.web.updatesTo(i.admin, version2)
	i.web.deletesUnit(created.ID)
	i.web.writes(i.web.writtenOfApp(created.ID), "{")

	i.web.downloadsVersion(version3, runtime.GOARCH)
	i.admin.createdApp("blog/other")
	i.admin.changed("remove", "blog/other")
	i.agent.waitForMessage("could not delete the images that nothing needs anymore")
	i.web.waitForImages(version1, version2, version3)

	i.admin.changed("apply", "blog/web")
	i.web.waitForImages(version2)
}

// Someone can write anything in a unit, and that must not keep the app from being repaired.
func TestAppWhoseUnitNamesNoPreviousImageIsAppliedAgain(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.editsUnit(created.ID, "nori.previous-image=", `nori.previous-image=%h "`)

	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}

func TestGoingBackFurtherAsksTheRegistry(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.updatesTo(admin, version3)
	web.waitForImages(version2, version3)

	admin.changed("go-back", "blog/web", "1")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image != created.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
	}
	downloaded := web.downloaded()
	if got := downloaded[len(downloaded)-1]; got != created.Image {
		t.Errorf("Podman downloaded %s, want the version of the revision 1, %s", got, created.Image)
	}
	web.waitForImages(version1, version3)
}

func TestGoingBackToAnImageThatNobodyHasIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.updatesTo(admin, version3)
	web.waitForImages(version2, version3)
	before, unit := admin.appNow(), web.unitOfApp(created.ID)
	web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125")

	r := admin.change("go-back", "blog/web", "1", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "the image "+created.Image+" does not exist")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image != before.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if got := web.containersOf(created.ID); got != 3 {
		t.Errorf("the app had %d containers, want the ones from before", got)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
}

// Another project can have downloaded a private image that this one cannot see anymore.
func TestGoingBackDoesNotUseAnImageThatOnlyAnotherAppHas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	created := admin.createdApp("blog/web")
	admin.createdApp("shop/web")
	web.updatesTo(admin, version2)
	web.updatesTo(admin, version3)
	web.waitForImages(version1, version2, version3)
	web.pullsWith("echo 'Error: unauthorized' >&2; exit 125")

	r := admin.change("go-back", "blog/web", "1", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "the project blog has no credential")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image == created.Image {
		t.Errorf("the app has the image %s, want another one than %s", now.Image, created.Image)
	}
}

func TestAppsWithTheSameImageWorkAfterOneOfThemChangesTwice(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.createdApp("blog/stopped")
	admin.changed("stop", "blog/stopped")
	web.updatesTo(admin, version2)
	web.updatesTo(admin, version3)
	web.waitForImages(version1, version2, version3)
	web.pullsWith("echo 'Error: connection refused' >&2; exit 125")

	admin.changed("start", "blog/stopped")
	admin.changed("restart", "blog/web")
	for _, a := range admin.apps() {
		if a.State != "running" {
			t.Errorf("the app %s is %s, want running", a.Name, a.State)
		}
	}
}

// A change that is undone brings back what the app had, with the image to go back to.
func TestImageStaysWhileAnOperationUsesIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesTo(admin, version2)
	web.downloadsVersion(version4, runtime.GOARCH)
	admin.createdApp("blog/other")
	web.waitForImages(version1, version2, version4)
	web.downloadsVersion(version3, runtime.GOARCH)
	web.failsToRunAppsWith(version3)
	release := web.holdsStarts()
	changing := readJSON[appOperation](admin, "app", "update-image", "blog/web", "--no-wait")
	admin.waitForStep(changing.ID, "starting")

	admin.changed("remove", "blog/other")
	web.waitForImages(version1, version2, version3)

	release()
	r := admin.nori("", "operation", "watch", changing.ID, "--json")
	checkFailure(t, r, "undone", "Nori went back to the revision that it had")
	web.waitForImages(version1, version2)
	web.pullsWith("echo 'Error: connection refused' >&2; exit 125")
	admin.changed("go-back", "blog/web", "1")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Image != created.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
	}
}

func TestMachineDoesNotKeepWhatNoAppHas(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(admin, web *computer){
		"after its app is removed": func(admin, web *computer) {
			web.updatesTo(admin, version2)
			web.waitForImages(version1, version2)
			admin.changed("remove", "blog/web")
		},
		"after a change that was undone": func(admin, web *computer) {
			web.downloadsVersion(version2, runtime.GOARCH)
			web.failsToRunAppsWith(version2)
			if r := admin.change("update-image", "blog/web"); r.exitCode != exitNotDone {
				admin.t.Errorf("app update-image exited with %d, want %d", r.exitCode, exitNotDone)
			}
			web.waitForImages(version1)
			admin.changed("remove", "blog/web")
		},
		"after a creation that failed": func(admin, web *computer) {
			web.downloadsVersion(version2, "riscv64")
			if r := admin.createApp("blog/other", "--image", "nginx:1.30"); r.exitCode != exitNotDone {
				admin.t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			web.waitForImages(version1)
			admin.changed("remove", "blog/web")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web")
			leave(admin, web)
			web.waitForImages()
		})
	}
}

func TestImageThatNoriDidNotDownloadStays(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		uses   func(web *computer) // before Nori downloads the image
		meets  func(web *computer) // after that
		before string              // version that has to stay
	}{
		"because it was there before": {
			uses: func(web *computer) { web.pullsWithoutNori("docker.io/library/nginx:1.29") },
		},
		"because it was there before with another name": {
			uses: func(web *computer) { web.pullsWithoutNori("docker.io/library/nginx:latest") },
		},
		"because someone gave it another name": {
			meets: func(web *computer) { web.pullsWithoutNori("docker.io/library/nginx:latest") },
		},
		"because someone has a container with it": {
			meets: func(web *computer) { web.runsWithoutNori(version1) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			if test.uses != nil {
				test.uses(web)
			}
			admin.createdApp("blog/web")
			if test.meets != nil {
				test.meets(web)
			}
			web.updatesTo(admin, version2)
			web.updatesTo(admin, version3)
			web.updatesTo(admin, version4)
			web.waitForImages(version1, version3, version4)
		})
	}
}

// The agent can end between the download and the moment when an app has the image.
func TestImageOfAnInterruptedOperationIsNotForgotten(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createdApp("blog/web")
	i.web.downloadsVersion(version2, runtime.GOARCH)
	release := i.startsChange("update-image", i.admin.appNow().ID)
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.web.startAgent("agent")
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })

	i.web.updatesTo(i.admin, version3)
	i.web.waitForImages(version2, version3)
	i.admin.changed("remove", "blog/web")
	i.web.waitForImages()
}
