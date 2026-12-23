package test

import (
	"path/filepath"
	"runtime"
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
