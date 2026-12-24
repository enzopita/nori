package test

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// downloadsVersionOf gives each image a version of its own, by a pattern of its name. Any
// other image has the version of digestOfImage.
func (c *computer) downloadsVersionOf(versions map[string]string) {
	c.t.Helper()
	c.pullsWith(givesVersions(versions))
}

// givesVersions is the script of downloadsVersionOf.
func givesVersions(versions map[string]string) string {
	var cases strings.Builder
	for pattern, digest := range versions {
		fmt.Fprintf(&cases, "%s) digest=%s ;;\n", pattern, digest)
	}
	return fmt.Sprintf(`case "$5" in
%s*) digest=%s ;;
esac
echo '[{"Digest":"'$digest'","Os":"linux","Architecture":"%s","Config":%s}]' >"$HOME/image.json"
`, cases.String(), digestOfImage, runtime.GOARCH, configOfImage)
}

// Nothing says that the machine needs an image before an app of the import has it, and
// each operation that ends deletes the images that nothing needs.
func TestImportKeepsItsImagesUntilItsAppsHaveThem(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.web.downloadsVersionOf(map[string]string{"*example/web*": version2, "*postgres*|*example/site*|*redis*": version3})
	file := strings.Replace(site, "image: example/site:1\n    restart: always", "image: example/web:1\n    restart: always", 1)
	s.id = s.admin.startsImport(file, nil).ID
	s.waitForStep("migrate", "running")
	s.waitForSuccess("cache")
	s.admin.createdApp("blog/web")
	s.admin.changed("remove", "blog/web")
	s.web.waitForImages(version2, version3)

	asked := s.web.downloads()
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", nil)
	if now := s.web.downloads(); now != asked {
		t.Errorf("the machine downloaded %d images after the downloads of the import, want none", now-asked)
	}

	if r := s.admin.removeProject("umami", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	s.web.waitForImages()
}

func TestImportThatCreatesNothingLeavesNoImage(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(`case "$5" in *redis*) echo 'Error: reading manifest: manifest unknown' >&2; exit 125 ;; esac`)
	o := admin.endedImport(admin.startsImport(site, nil).ID)
	if o.Result != "failed" {
		t.Errorf("the import has %s, want failed", o.Result)
	}
	if !slices.ContainsFunc(web.downloaded(), func(image string) bool { return strings.Contains(image, "postgres") }) {
		t.Errorf("the machine downloaded %q, want another image before the one that fails", web.downloaded())
	}
	web.waitForImages()
}
