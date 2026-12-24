package test

import (
	"slices"
	"strings"
	"testing"
)

// The machines have an image of Docker Hub, and a copy of it from a private registry, which has
// another digest there.
const (
	publicImage  = "docker.io/library/nginx"
	privateImage = "ghcr.io/owner/site"

	publicExact  = publicImage + "@" + version1
	privateExact = privateImage + "@" + version2

	// indexOfPublic is the digest of an index, which has the public image for this computer.
	indexOfPublic = version4
)

// givesCopies makes the tags of the private registry have a version, and the ones of Docker Hub
// another one. Only the project blog has a credential for the private one.
func (c *computer) givesCopies(private, public string) {
	c.t.Helper()
	c.pullsWith(givesPrivateImages("ghcr.io", "octocat", registryPassword) +
		givesVersions(map[string]string{"ghcr.io/*": private, "docker.io/*": public}))
}

// startServerWithCopies does what startServerWithMachine does, on a machine that gets the
// copies of the same image.
func startServerWithCopies(t *testing.T) (admin, web *computer) {
	t.Helper()
	_, admin, web = startServerWithMachine(t)
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	web.hasCopy(version2, version1)
	web.givesCopies(version2, version1)
	return admin, web
}

// checkImage checks which exact version of its image an app has.
func (c *computer) checkImage(name, want string) {
	c.t.Helper()
	if got := readJSON[app](c, "app", "show", name).Image; got != want {
		c.t.Errorf("the app %s has the image %s, want %s", name, got, want)
	}
}

// checkDownloadsAgain checks that some apps can get their images again, after every tag moved
// and the machine lost all of its images.
func (c *computer) checkDownloadsAgain(web *computer, names ...string) {
	c.t.Helper()
	web.givesCopies(version3, version3)
	web.losesImages()
	for _, name := range names {
		if r := c.change("apply", name); r.exitCode != 0 {
			c.t.Errorf("app apply %s exited with %d: %s", name, r.exitCode, r.stderr)
		}
	}
}

func TestAppsKeepTheDigestThatTheirRegistryHas(t *testing.T) {
	t.Parallel()
	public, private := [2]string{"blog/public", "nginx:1.29"}, [2]string{"blog/private", privateImage + ":1"}
	for name, order := range map[string][][2]string{
		"the public image first":  {public, private},
		"the private image first": {private, public},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, web := startServerWithCopies(t)
			for _, one := range order {
				if r := admin.createApp(one[0], "--image", one[1]); r.exitCode != 0 {
					t.Fatalf("app create %s exited with %d: %s", one[0], r.exitCode, r.stderr)
				}
			}
			admin.checkImage("blog/public", publicExact)
			admin.checkImage("blog/private", privateExact)
			admin.checkDownloadsAgain(web, "blog/public", "blog/private")
		})
	}
}

func TestEachActionKeepsTheDigestThatTheRegistryHas(t *testing.T) {
	t.Parallel()
	for name, act := range map[string]func(admin, web *computer) result{
		"change": func(admin, _ *computer) result {
			admin.createdApp("blog/web")
			return admin.change("change", "blog/web", "--image", privateImage+":1")
		},
		"update the image": func(admin, web *computer) result {
			web.givesCopies(version3, version1)
			admin.createdApp("blog/web", "--image", privateImage+":1")
			web.givesCopies(version2, version1)
			return admin.change("update-image", "blog/web")
		},
		"create a job": func(admin, _ *computer) result {
			return admin.createApp("blog/web", "--job", "--image", privateImage+":1")
		},
		"create from a digest": func(admin, _ *computer) result {
			return admin.createApp("blog/web", "--image", privateExact)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, web := startServerWithCopies(t)
			admin.createdApp("blog/public")

			if r := act(admin, web); r.exitCode != 0 {
				t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
			}
			admin.checkImage("blog/web", privateExact)
			admin.checkDownloadsAgain(web, "blog/web")
		})
	}
}

func TestImportKeepsTheDigestsThatTheRegistriesHave(t *testing.T) {
	t.Parallel()
	admin, _ := startServerWithCopies(t)
	admin.createdApp("blog/public")
	path := admin.writeCompose(`
name: umami
services:
  public: {image: nginx:1.29, restart: always}
  site: {image: "`+privateImage+`:1", restart: always}
`, nil)

	if r := admin.nori(registryPassword, "import", path, "--yes", "--registry", "ghcr.io=octocat"); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.checkImage("umami/public", publicExact)
	admin.checkImage("umami/site", privateExact)
}

// Two downloads of the same image can end together, and Podman then says of both what came
// with the last one.
func TestDownloadThatComesBetweenDoesNotChangeTheDigestOfAnApp(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		private, public string // versions that the tags have
		asked           []string
	}{
		"with one digest":                   {version2, version1, []string{":1", "@" + version1, ":1", "@" + version2}},
		"with an index":                     {version2, indexOfPublic, []string{":1", "@" + version1, ":1", "@" + version2}},
		"with the same digest and an index": {version1, indexOfPublic, []string{":1", "@" + version1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, web := startServerWithCopies(t)
			web.hasIndex(indexOfPublic)
			web.givesCopies(test.private, test.public)
			web.comesBetween(publicImage + ":1.29")

			admin.createdApp("blog/web", "--image", privateImage+":1")
			admin.checkImage("blog/web", privateImage+"@"+test.private)
			var asked []string
			for _, name := range web.askedOfRegistries() {
				asked = append(asked, strings.TrimPrefix(name, privateImage))
			}
			if !slices.Equal(asked, test.asked) {
				t.Errorf("Podman was asked for %q, want %q", asked, test.asked)
			}
			admin.checkDownloadsAgain(web, "blog/web")
		})
	}
}

func TestRegistryThatGivesNothingByItsDigestIsAskedAFewTimes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(`case "$5" in *@*) echo "Error: reading manifest: manifest unknown" >&2; exit 125 ;; esac`)

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not created",
		"the registry docker.io gives the image docker.io/library/nginx:1.29, but not by its digest, as "+publicExact)
	const attempts = 8 // each one asks for the tag and for its digest
	if got := len(web.askedOfRegistries()); got != 2*attempts {
		t.Errorf("Podman was asked %d times, want %d: %q", got, 2*attempts, strings.Join(web.askedOfRegistries(), ", "))
	}
}

func TestAppsKeepTheVersionForTheirArchitecture(t *testing.T) {
	t.Parallel()
	admin, web := startServerWithCopies(t)
	web.hasIndex(indexOfPublic)
	web.givesCopies(version2, indexOfPublic)

	admin.createdApp("blog/first")
	admin.createdApp("blog/private", "--image", privateImage+":1") // whose manifest Podman then says of both
	admin.createdApp("blog/second")
	admin.checkImage("blog/first", publicExact)
	admin.checkImage("blog/private", privateExact)
	admin.checkImage("blog/second", publicExact)
	want := []string{publicImage + ":1.29", publicExact, privateImage + ":1", privateExact, publicImage + ":1.29"}
	if got := web.askedOfRegistries(); !slices.Equal(got, want) {
		t.Errorf("Podman was asked for %q, want %q", got, want)
	}
	admin.checkDownloadsAgain(web, "blog/first", "blog/private", "blog/second")
}

// Somebody can copy only the version for one architecture, which then has the same digest in
// both registries, and the private one does not have the index.
func TestAppKeepsWhatItsRegistryHasIfOnlyAnotherOneHasTheIndex(t *testing.T) {
	t.Parallel()
	admin, web := startServerWithCopies(t)
	web.hasIndex(indexOfPublic)
	web.givesCopies(version1, indexOfPublic)
	admin.createdApp("blog/public")
	web.forgetsAsked()

	exact := privateImage + "@" + version1
	admin.createdApp("blog/web", "--image", privateImage+":1")
	admin.checkImage("blog/web", exact)
	if got, want := web.askedOfRegistries(), []string{privateImage + ":1", exact}; !slices.Equal(got, want) {
		t.Errorf("Podman was asked for %q, want %q", got, want)
	}
	admin.checkDownloadsAgain(web, "blog/web")
}
