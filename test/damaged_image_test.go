package test

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// getsImage has the actions that get an image. Each one makes the app blog/web be ready for
// it, and returns the version that the action needs and what the command takes.
var getsImage = map[string]struct {
	action  string
	prepare func(admin, web *computer) (digest string, args []string)
	state   string // of the app in the end
}{
	"create an app": {"create", func(*computer, *computer) (string, []string) {
		return version1, []string{"--image", "nginx:1.29"}
	}, "running"},
	"change": {"change", func(admin, web *computer) (string, []string) {
		admin.createdApp("blog/web")
		web.downloadsVersion(version2, runtime.GOARCH)
		return version2, []string{"--image", "nginx:1.30"}
	}, "running"},
	"update the image": {"update-image", func(admin, web *computer) (string, []string) {
		admin.createdApp("blog/web")
		web.downloadsVersion(version2, runtime.GOARCH)
		return version2, nil
	}, "running"},
	"go back": {"go-back", func(admin, web *computer) (string, []string) {
		admin.createdApp("blog/web")
		web.updatesTo(admin, version2)
		web.waitForImages(version1, version2)
		return version1, []string{"1"}
	}, "running"},
	"apply": {"apply", func(admin, _ *computer) (string, []string) {
		admin.createdApp("blog/web")
		return version1, nil
	}, "running"},
	"create a job": {"create", func(*computer, *computer) (string, []string) {
		return version1, []string{"--image", "nginx:1.29", "--job"}
	}, "finished"},
}

func TestImageThatPodmanCannotReadIsDownloadedAgain(t *testing.T) {
	t.Parallel()
	for name, test := range getsImage {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			digest, args := test.prepare(admin, web)
			web.damagesImage(digest, unreadable)

			admin.changed(test.action, "blog/web", args...)
			if now := admin.appNow().State; now != test.state {
				t.Errorf("the app is %s, want %s", now, test.state)
			}
			if web.isDamaged(digest) {
				t.Error("the machine still has the damaged image")
			}
			if !web.hasImage(digest) {
				t.Error("the machine does not have the image")
			}
		})
	}
}

// It is up to the person, who learns what to do.
func TestDamagedImageThatSomeoneElseUsesStays(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before, after func(web *computer) // the first app of Nori
		why           string
	}{
		"because it was there before": {
			before: func(web *computer) { web.pullsWithoutNori("docker.io/library/nginx:1.29") },
			after:  func(*computer) {},
			why:    "because Nori did not download it",
		},
		"because someone gave it another name": {
			before: func(*computer) {},
			after:  func(web *computer) { web.pullsWithoutNori("docker.io/library/nginx:latest") },
			why:    "because someone also named it docker.io/library/nginx:latest",
		},
		"because someone has a container with it": {
			before: func(*computer) {},
			after:  func(web *computer) { web.runsWithoutNori(version1) },
			why:    "because a container uses it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			test.before(web)
			admin.createdApp("blog/web")
			test.after(web)
			web.damagesImage(version1, unreadable)

			r := admin.createApp("blog/other", "--image", "nginx:1.29", "--json")
			checkFailure(t, r, "failed", "the image docker.io/library/nginx:1.29 is damaged on the machine", test.why,
				"podman rmi --force "+filepath.Base(web.folderOfImage(version1)))
			if !web.hasImage(version1) {
				t.Error("the machine does not have the image anymore")
			}
		})
	}
}

// As when the disk does not keep what Podman writes.
func TestImageThatStaysDamagedIsDownloadedTwiceAtMost(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	damage := filepath.Join(web.folderOfImage(version1), "damage")
	web.pullsWith(`mkdir -p "` + filepath.Dir(damage) + `"; echo ` + unreadable + ` >"` + damage + `"`)

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
	checkFailure(t, r, "failed", "the image docker.io/library/nginx:1.29 is damaged on the machine: Podman cannot read it", "podman system check")
	if got := web.downloads(); got != 2 {
		t.Errorf("the machine downloaded the image %d times, want 2", got)
	}
}

// holdsFlush makes nori wait until the test calls release, between a download and the moment
// in which its files are on the disk.
func (c *computer) holdsFlush() (release func()) {
	c.t.Helper()
	c.write(filepath.Join(c.home, "flush.sh"), waitsToGoOn, 0o600)
	return c.goesOn
}

// losesAgent stops the agent, and leaves a file without its content in the images of some
// digests. Podman does not notice that.
func (i *interruption) losesAgent(digests ...string) {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.goesOn() // so that nothing of the stand-in for Podman stays
	for _, digest := range digests {
		waitUntil(i.t, "the machine has the image "+digest, func() bool { return i.web.hasImage(digest) })
		i.web.damagesImage(digest, withEmptyFile)
	}
}

// losesPower does what losesAgent does, on a machine that started again since.
func (i *interruption) losesPower(digests ...string) {
	i.t.Helper()
	i.losesAgent(digests...)
	i.web.write(filepath.Join(i.web.home, bootName), "33a0ebd6-9e43-4e0c-8a4f-3f7c0c6f8d0b\n", 0o600)
}

// downloadsHalfway begins to create the app blog/web, and stops when Podman downloaded its
// image, which is version1, and Nori does not know yet that it is on the disk.
func (i *interruption) downloadsHalfway() {
	i.t.Helper()
	i.web.holdsFlush()
	i.operation = i.admin.startsApp().ID
	waitUntil(i.t, "Podman downloaded the image", func() bool { return i.web.hasImage(version1) })
}

func TestInterruptedDownloadBeginsAgain(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.downloadsHalfway()
	i.losesPower(version1)
	i.web.startAgent("agent")

	if o := i.admin.ended(i.operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if i.web.isDamaged(version1) {
		t.Error("the app has the image that the loss of power damaged")
	}
	i.admin.changed("remove", "blog/web")
	i.web.waitForImages() // because it is still one that Nori downloaded
}

// Each of the two finds what the other one is about to delete, or has just downloaded.
func TestInterruptedDownloadsOfTheSameImageBeginAgainTogether(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]string{"with one name": "nginx:1.29", "with two names": "nginx:latest"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.holdsDownloads()
			operations := []string{
				i.admin.startsApp().ID,
				readJSON[appOperation](i.admin, "app", "create", "blog/other", "--image", other, "--no-wait").ID,
			}
			waitUntil(t, "Podman downloads for both", func() bool { return i.web.downloads() == 2 })
			i.losesPower(version1)
			i.web.startAgent("agent")

			for _, id := range operations {
				if o := i.admin.ended(id); o.Result != "succeeded" {
					t.Errorf("the operation %s has %s (%s), want succeeded", id, o.Result, o.Reason)
				}
			}
			if i.web.isDamaged(version1) {
				t.Error("the apps have the image that the loss of power damaged")
			}
		})
	}
}

// Linux still has all the files then.
func TestDownloadGoesOnAfterOnlyItsAgentStopped(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.downloadsHalfway()
	i.losesAgent(version1)
	i.web.startAgent("agent")

	if o := i.admin.ended(i.operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if !i.web.isDamaged(version1) {
		t.Error("Nori deleted the image, although its machine did not start again")
	}
}

// The other images have nothing to do with the download that was interrupted.
func TestOtherImagesStayAfterAnInterruptedDownload(t *testing.T) {
	t.Parallel()
	for name, downloads := range map[string]func(i *interruption){
		"one that Nori downloaded before": func(i *interruption) {
			i.admin.createdApp("blog/other", "--image", "nginx:1.30")
			i.web.downloadsVersion(version1, runtime.GOARCH)
			i.downloadsHalfway()
		},
		"one that Nori downloaded meanwhile": func(i *interruption) {
			i.web.pullsWith(`case "$5" in *:1.29) ` + waitsToGoOn + ` ;; esac`)
			i.operation = i.admin.startsApp().ID
			waitUntil(i.t, "Podman downloads the image", func() bool { return i.web.downloads() == 1 })
			i.admin.createdApp("blog/other", "--image", "nginx:1.30")
			i.web.downloadsVersion(version1, runtime.GOARCH)
		},
		"one that someone else downloaded meanwhile": func(i *interruption) {
			i.web.downloadsVersion(version1, runtime.GOARCH)
			i.downloadsHalfway()
			i.web.downloadsVersion(version2, runtime.GOARCH)
			i.web.pullsWithoutNori("docker.io/library/nginx:1.30")
			i.web.downloadsVersion(version1, runtime.GOARCH)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.web.downloadsVersion(version2, runtime.GOARCH)
			downloads(i)
			i.losesPower(version1, version2)
			i.web.startAgent("agent")

			if o := i.admin.ended(i.operation); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if i.web.isDamaged(version1) {
				t.Error("the app has the image that the loss of power damaged")
			}
			if !i.web.isDamaged(version2) {
				t.Error("Nori deleted the other image")
			}
		})
	}
}

// usesInterruptedDownload lets a person have a container with an image that a loss of power
// damaged, and checks that Nori then neither uses nor deletes it.
func (i *interruption) usesInterruptedDownload() {
	i.t.Helper()
	i.downloadsHalfway()
	i.losesPower(version1)
	i.web.runsWithoutNori(version1)
	i.web.startAgent("agent")
	o := i.admin.ended(i.operation)
	if want := "because a container uses it"; o.Result != "failed" || !strings.Contains(o.Reason, want) {
		i.t.Fatalf("the operation has %s (%s), want failed, and that it says %q", o.Result, o.Reason, want)
	}
}

func TestInterruptedDownloadThatSomeoneUsesIsNeverUsed(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.usesInterruptedDownload()

	r := i.admin.createApp("blog/other", "--image", "nginx:1.29", "--json")
	checkFailure(t, r, "failed", "the machine started again while Podman downloaded it", "podman rmi --force "+filepath.Base(i.web.folderOfImage(version1)))
	if !i.web.hasImage(version1) {
		t.Error("the machine does not have the image anymore")
	}
}

func TestInterruptedDownloadBeginsAgainOnceAPersonDeletedIt(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.usesInterruptedDownload()
	i.web.losesImages()
	before := i.web.downloads()

	i.admin.createdApp("blog/other")
	if got := i.web.downloads() - before; got != 1 {
		t.Errorf("the machine downloaded the image %d times, want 1", got)
	}
}

// Nori makes the image itself, and the machine can stop again before it is deleted.
func TestImageThatNoriMakesToDeleteOthersDoesNotStay(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.downloadsHalfway()
	i.web.downloadsVersion(version2, runtime.GOARCH)
	i.web.pullsWithoutNori("localhost/nori-interrupted-download:latest")
	i.web.downloadsVersion(version1, runtime.GOARCH)
	i.losesPower()
	i.web.startAgent("agent")

	if o := i.admin.ended(i.operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if i.web.hasImage(version2) {
		t.Error("the image is still there")
	}
}

func TestNothingIsDownloadedWhileAnInterruptedDownloadCannotBeDeleted(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.downloadsHalfway()
	i.losesPower(version1)
	layers := filepath.Join(i.web.home, "overlay-layers", "layers.json")
	i.web.write(layers, "{", 0o600)
	i.web.startAgent("agent")

	o := i.admin.ended(i.operation)
	if want := "Nori cannot delete what that left, which can be damaged: cannot read " + layers; o.Result != "failed" || !strings.Contains(o.Reason, want) {
		t.Errorf("the operation has %s (%s), want failed, and that it says %q", o.Result, o.Reason, want)
	}
	if got := i.web.downloads(); got != 1 {
		t.Errorf("Podman was asked for the image %d times, want 1, which was interrupted", got)
	}
	i.web.write(layers, "[]", 0o600)
	i.admin.createdApp("blog/other")
}
