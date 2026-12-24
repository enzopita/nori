package test

import (
	"runtime"
	"slices"
	"testing"
)

// otherIndex is the digest of another index of the public image, with the same version for
// this computer. Only what it has for other architectures is different.
const otherIndex = version3

// givesIndex makes every tag have an index of the public image from now on.
func (c *computer) givesIndex(digest string) {
	c.t.Helper()
	c.hasIndex(digest)
	c.downloadsVersion(digest, runtime.GOARCH)
}

// Podman does not say which index came with a download, if the image had one already.
func TestAppKeepsTheVersionForItsArchitectureWhateverIndexItsTagHas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	for name, index := range map[string]string{"blog/first": indexOfPublic, "blog/second": otherIndex} {
		web.givesIndex(index)
		web.forgetsAsked()
		admin.createdApp(name)
		admin.checkImage(name, publicExact)
		if asked := web.askedOfRegistries(); !slices.Contains(asked, publicImage+":1.29") {
			t.Errorf("for %s, Podman was asked for %q, want the tag too", name, asked)
		}
	}
	admin.checkDownloadsAgain(web, "blog/first", "blog/second")
}

func TestAppKeepsTheIndexThatAPersonNames(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.givesIndex(indexOfPublic)
	exact := publicImage + "@" + indexOfPublic

	admin.createdApp("blog/web", "--image", exact)
	admin.checkImage("blog/web", exact)
}

// The app has the digest of a version for one architecture, and its tag the one of an index.
func TestAppHearsOnlyOfANewerImageAndNotOfAnotherIndex(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.givesIndex(indexOfPublic)
	admin.createdApp("blog/web")
	admin.checkImage("blog/web", publicExact)
	for _, index := range []string{indexOfPublic, otherIndex} {
		web.givesIndex(index)
		admin.changed("update-image", "blog/web")
		if now := admin.appNow().Revision.Number; now != 1 {
			t.Errorf("while the tag has the index %s of the same image, the app is at the revision %d, want 1", index, now)
		}
	}

	web.downloadsVersion(version2, runtime.GOARCH)
	admin.changed("update-image", "blog/web")
	admin.checkImage("blog/web", publicImage+"@"+version2)
	web.pullsWith(noRegistry)
	admin.changed("go-back", "blog/web", "1")
	admin.checkImage("blog/web", publicExact)
}
