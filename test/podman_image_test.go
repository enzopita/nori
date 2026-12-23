package test

import (
	"slices"
	"strings"
	"testing"
)

// serving is an image whose app answers with a text.
func serving(text string) appImage { return appImage{command: []string{"serve", text}} }

// waitForImages waits until the machine has this many images of the test. Nori deletes
// what nothing needs right after an operation.
func (m *podmanMachine) waitForImages(want int) {
	m.t.Helper()
	var images []string
	waitUntil(m.t, "the machine has only the images that something needs", func() bool {
		images = m.images()
		return len(images) == want
	})
}

func TestPodmanAppGetsTheNewestImageAndGoesBackWithoutTheRegistry(t *testing.T) {
	t.Parallel()
	for name, inIndex := range map[string]bool{"of an image with one version": false, "of an image for several architectures": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			registry := m.startRegistry()
			first, second := serving("first"), serving("second")
			first.inIndex, second.inIndex = inIndex, inIndex
			created := admin.createdApp("blog/web", "--image", registry.push("1", first))

			if r := admin.change("update-image", "blog/web"); !strings.Contains(r.stdout, "already, so nothing changed") {
				t.Errorf("app update-image printed %q, want that nothing changed: %s", r.stdout, r.stderr)
			}
			if got := m.starts(created); got != 1 {
				t.Errorf("systemd started the app %d times, want only for its creation", got)
			}

			registry.push("1", second)
			admin.changed("update-image", "blog/web")
			if got := m.answer(admin.appNow()); got != "second" {
				t.Errorf("the app answers %q, want second", got)
			}

			registry.server.Close()
			admin.changed("go-back", "blog/web", "1")
			now := admin.appNow()
			if got := m.answer(now); got != "first" {
				t.Errorf("the app that went back answers %q, want first", got)
			}
			if now.Image != created.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
			}
			m.waitForImages(2)
		})
	}
}

func TestPodmanAppsWithTheSameImageWorkAfterOneOfThemChangesTwice(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	image := registry.push("1", serving("first"))
	stopped := admin.createdApp("blog/stopped", "--image", image)
	admin.changed("stop", "blog/stopped")
	admin.createdApp("blog/web", "--image", image)
	for _, text := range []string{"second", "third"} {
		registry.push("1", serving(text))
		admin.changed("update-image", "blog/web")
	}
	m.waitForImages(3)
	registry.server.Close()

	admin.changed("start", "blog/stopped")
	if got, err := m.fetch(stopped, "http://stopped:8080"); err != nil || got != "first" {
		t.Errorf("the app that was stopped answers %q (%v), want first", got, err)
	}
	admin.changed("restart", "blog/web")
	if got := m.answer(admin.appNow()); got != "third" {
		t.Errorf("the app that changed answers %q, want third", got)
	}
	admin.changed("remove", "blog/stopped")
	m.waitForImages(2)
	admin.changed("remove", "blog/web")
	m.waitForImages(0)
}

func TestPodmanGoingBackToAnImageThatIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", serving("first")))
	for _, text := range []string{"second", "third"} {
		registry.push("1", serving(text))
		admin.changed("update-image", "blog/web")
	}
	m.waitForImages(2)
	before := admin.appNow()
	registry.withdraw()

	r := admin.change("go-back", "blog/web", "1", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "the image "+created.Image+" does not exist")
	now := admin.appNow()
	if now.State != "running" || now.Image != before.Image || *now.Revision != *before.Revision {
		t.Errorf("the app is %+v, want %+v", now, before)
	}
	if got := m.answer(now); got != "third" {
		t.Errorf("the app answers %q, want third", got)
	}
	if got := m.starts(now); got != 3 {
		t.Errorf("systemd started the app %d times, want 3: going back began nothing", got)
	}
}

func TestPodmanImageOfSomeoneElseStays(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	images := map[string]string{}
	for _, name := range []string{"before", "named", "used", "web"} {
		images[name] = registry.push(name, serving(name))
	}
	m.run("podman", "pull", "--quiet", "docker.io/"+images["before"]) // a machine can have no registry for short names
	started := map[string]appOperation{}
	for name, image := range images {
		started[name] = readJSON[appOperation](admin, "app", "create", "blog/"+name, "--image", image, "--no-wait")
	}
	for name, operation := range started {
		if r := admin.operate("operation", "watch", operation.ID); r.exitCode != 0 {
			t.Fatalf("the app %s was not created: %s", name, r.stderr)
		}
	}
	m.run("podman", "tag", images["named"], "localhost/"+m.name+"-image")
	m.run("podman", "create", "--name", m.name, images["used"])
	var kept []string
	for _, name := range []string{"before", "named", "used"} {
		kept = append(kept, strings.TrimSpace(m.run("podman", "image", "inspect", "--format", "{{.Id}}", images[name])))
	}
	slices.Sort(kept)
	// The image then has two names, which are both of Nori.
	admin.changed("change", "blog/web", "--variable", "A=1")

	for _, name := range []string{"before", "named", "used", "web"} {
		admin.changed("remove", "blog/"+name)
	}
	m.waitForImages(len(kept))
	if got := m.images(); !slices.Equal(got, kept) {
		t.Errorf("the machine has the images %v, want the ones of someone else, %v", got, kept)
	}
}
