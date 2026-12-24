package test

import (
	"fmt"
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

// Podman does not say which index came with a download, if the image had all of them already.
// The digest of the version for this computer is then the only one that the tag has for sure.
func TestAppDoesNotKeepAnIndexThatItsTagMayNotHave(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(admin, web *computer){
		"after another app got the other one": func(admin, _ *computer) {
			admin.createdApp("blog/second")
		},
		"after another app got the other one by its digest": func(admin, _ *computer) {
			admin.createdApp("blog/second", "--image", publicImage+"@"+otherIndex)
		},
		"after somebody downloaded the other one": func(_, web *computer) {
			web.pullsWithoutNori(publicImage + ":1.30")
		},
	} {
		for tag, index := range map[string]string{"the first one": indexOfPublic, "the other one": otherIndex} {
			t.Run(name+", while the tag has "+tag, func(t *testing.T) {
				t.Parallel()
				_, admin, web := startServerWithMachine(t)
				web.givesIndex(indexOfPublic)
				admin.createdApp("blog/first")
				web.givesIndex(otherIndex)
				comes(admin, web)
				web.givesIndex(index)
				web.forgetsAsked()

				admin.createdApp("blog/web")
				admin.checkImage("blog/first", publicImage+"@"+indexOfPublic)
				admin.checkImage("blog/web", publicExact)
				web.forgetsAsked()
				admin.createdApp("blog/again")
				admin.checkImage("blog/again", publicExact)
				if got, want := web.askedOfRegistries(), []string{publicImage + ":1.29"}; !slices.Equal(got, want) {
					t.Errorf("for one more app, Podman was asked for %q, want %q", got, want)
				}

				web.givesIndex(indexOfPublic) // which the registry still has
				admin.checkDownloadsAgain(web, "blog/first", "blog/web")
			})
		}
	}
}

// The registry has both indexes, so it would not refuse the one of the other download.
func TestAppDoesNotKeepTheIndexOfADownloadThatCameBetween(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.givesIndex(indexOfPublic)
	admin.createdApp("blog/first")
	web.keepsFile("after-pull.sh", fmt.Sprintf(`if [ "$4" != /dev/null ] && mkdir "$HOME/came-between" 2>/dev/null; then
	cp "$HOME/image-index" "$HOME/index-before"
	cp "$HOME/image.json" "$HOME/image-before"
	echo %[1]s %[2]s >"$HOME/image-index"
	sed -i s/%[3]s/%[1]s/ "$HOME/image.json"
	"$0" %[4]s--quiet --authfile /dev/null %[5]s:1.30 >/dev/null
	mv "$HOME/index-before" "$HOME/image-index"
	mv "$HOME/image-before" "$HOME/image.json"
fi`, otherIndex, version1, indexOfPublic, askToDownload, publicImage))

	admin.createdApp("blog/web")
	admin.checkImage("blog/web", publicExact)
}

// The app has the digest of a version for one architecture, and its tag the one of an index.
func TestAppWithTheVersionOfItsArchitectureHearsOnlyOfANewerImage(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.givesIndex(indexOfPublic)
	admin.createdApp("blog/first")
	web.givesIndex(otherIndex)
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
