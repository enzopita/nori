package test

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// logins are the ways in which registries ask who wants an image.
func logins() map[string]login {
	return map[string]login{
		"that asks for the password": {password: rand.Text()},
		"that gives a token for it":  {password: rand.Text(), token: rand.Text()},
	}
}

// startsOfLogin returns how the password of octocat begins, as it is and as a registry
// receives it, because what repeats them can cut them.
func startsOfLogin(password string) (patterns string) {
	return password[:12] + "\n" + base64.StdEncoding.EncodeToString([]byte("octocat:"+password[:4])) + "\n"
}

// findPassword lists where the machine has a part of the password of octocat: the
// files of the agent, Podman and systemd, the processes of the user, and their log.
// The password is not in the program of the tests, which every image has.
func (m *podmanMachine) findPassword(password string) string {
	m.t.Helper()
	// In an argument, the search would find itself.
	patterns := filepath.Join(m.t.TempDir(), "patterns")
	if err := os.WriteFile(patterns, []byte(startsOfLogin(password)), 0o600); err != nil {
		m.t.Fatal(err)
	}
	config, err := os.UserConfigDir()
	if err != nil {
		m.t.Fatal(err)
	}
	storage := strings.TrimSpace(m.run("podman", "info", "--format", "{{.Store.GraphRoot}}"))
	// What disappears meanwhile, because other tests use the machine, is no failure.
	// The files of images and volumes are not what Podman writes about them.
	found := m.run("podman", "unshare", "sh", "-c", `
grep -rlsF --devices=skip --exclude-dir=overlay --exclude-dir=volumes -f "$0" "$@"
for process in /proc/[0-9]*; do
	grep -lsF -f "$0" "$process/environ" "$process/cmdline"
	for file in "$process"/fd/*; do
		case "$(readlink "$file")" in /memfd:*) grep -lsF -f "$0" "$file" ;; esac
	done
done
true`, patterns, m.data, filepath.Join(config, "containers"), os.Getenv("XDG_RUNTIME_DIR"), storage)
	// In the namespace of podman unshare, the user is root, who has another journal.
	return found + m.run("sh", "-c", `
journalctl --user --no-pager --output export --since -10min | grep -qF -f "$0" && echo the journal
true`, patterns)
}

// checkKeepsNothing checks that the machine has the password of octocat nowhere.
func (m *podmanMachine) checkKeepsNothing(password string) {
	m.t.Helper()
	if found := m.findPassword(password); found != "" {
		m.t.Errorf("the machine has the password here:\n%s", found)
	}
}

func TestPodmanAppIsCreatedFromAPrivateImage(t *testing.T) {
	t.Parallel()
	for name, asks := range logins() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			registry := m.startPrivateRegistry(asks)
			image := registry.push("1", appImage{command: []string{"serve", "hello"}, inIndex: true})
			admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)

			created := admin.createdApp("blog/web", "--image", image)
			if want := "running"; created.State != want {
				t.Errorf("the app is %s, want %s", created.State, want)
			}
			m.checkKeepsNothing(asks.password)
			if shown := m.run("podman", "container", "inspect", appPrefix+created.ID); strings.Contains(shown, asks.password) {
				t.Error("Podman shows the password with the container of the app")
			}
		})
	}
}

func TestPodmanAppRestartsWithoutTheRegistryAndTheCredential(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	asks := login{password: rand.Text()}
	registry := m.startPrivateRegistry(asks)
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)
	created := admin.createdApp("blog/web", "--image", image)

	admin.changeCredential("remove", "blog", registry.host(), "")
	registry.server.Close()
	for what, starts := range map[string]func(m *podmanMachine, admin *computer){ //nolint:paralleltest // the cases share a server
		"systemd restarts it": func(m *podmanMachine, _ *computer) {
			m.run("systemctl", "--user", "restart", appPrefix+created.ID)
		},
		"nori restarts it": func(_ *podmanMachine, admin *computer) { admin.changed("restart", "blog/web") },
		"nori stops it and starts it": func(_ *podmanMachine, admin *computer) {
			admin.changed("stop", "blog/web")
			admin.changed("start", "blog/web")
		},
	} {
		t.Run(what, func(t *testing.T) {
			m, admin := m.in(t), admin.in(t)
			before := m.container(created)
			starts(m, admin)
			now := m.container(created)
			if now == "" {
				t.Error("the app has no container")
			}
			if now == before {
				t.Errorf("the app has the container %q, want another one", now)
			}
			if state := m.inspect(created, "{{.State.Status}}"); state != "running" {
				t.Errorf("the container of the app is %s, want running", state)
			}
		})
	}
}

// checkAsItWas checks that the app blog/web, or another one that answers like it, still
// runs in the container that it had.
func (m *podmanMachine) checkAsItWas(admin *computer, before app, container, when string) {
	m.t.Helper()
	now := readJSON[app](admin, "app", "show", before.Project+"/"+before.Name)
	if now.State != "running" {
		m.t.Errorf("%s, the app is %s, want running", when, now.State)
	}
	if now.Image != before.Image {
		m.t.Errorf("%s, the app has the image %s, want %s", when, now.Image, before.Image)
	}
	if *now.Revision != *before.Revision {
		m.t.Errorf("%s, the app has the revision %+v, want %+v", when, *now.Revision, *before.Revision)
	}
	if got := m.container(before); got != container {
		m.t.Errorf("%s, the app has the container %q, want %q", when, got, container)
	}
	if got := m.answer(before); got != "hello" {
		m.t.Errorf("%s, the app answers %q, want hello", when, got)
	}
}

func TestPodmanChangeAsksTheRegistryWithTheCredentialOfTheProject(t *testing.T) {
	t.Parallel()
	for name, asks := range logins() {
		t.Run("from a registry "+name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog", "shop")
			registry := m.startPrivateRegistry(asks)
			first := registry.push("1", appImage{command: []string{"serve", "hello"}})
			second := registry.push("2", appImage{command: []string{"serve", "changed"}})
			for _, project := range []string{"blog", "shop"} {
				admin.addRegistryCredential(project, registry.host(), "octocat", asks.password)
			}
			ofBlog := admin.createdApp("blog/web", "--image", second)
			before := admin.createdApp("shop/web", "--image", first)
			container := m.container(before)
			if images := m.images(); len(images) != 2 {
				t.Fatalf("the machine has the images %v, want the ones of the two apps", images)
			}

			admin.changeCredential("remove", "shop", registry.host(), "")
			for image, args := range map[string][]string{
				"the image that the app has":             {"--variable", "A=1"},
				"the image of another project":           {"--image", second},
				"the image of another project by digest": {"--image", ofBlog.Image},
			} {
				r := admin.change("change", "shop/web", append(args, "--json")...)
				checkFailure(t, r, "failed", "the app shop/web was not changed, and is as it was", "the project shop has no credential for "+registry.host())
				m.checkAsItWas(admin, before, container, "after a change to "+image)
			}

			admin.addRegistryCredential("shop", registry.host(), "octocat", asks.password)
			admin.changed("change", "shop/web", "--image", second)
			if got := m.answer(before); got != "changed" {
				t.Errorf("with the credential again, the app answers %q, want changed", got)
			}
			m.checkKeepsNothing(asks.password)
		})
	}
}

func TestPodmanAppGoesOnWhenItsRegistryRefusesAChange(t *testing.T) {
	t.Parallel()
	for name, asks := range logins() {
		t.Run("from a registry "+name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			registry := m.startPrivateRegistry(asks)
			first := registry.push("1", appImage{command: []string{"serve", "hello"}})
			second := registry.push("2", appImage{command: []string{"serve", "changed"}})
			admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)
			before := admin.createdApp("blog/web", "--image", first)
			container, wrong := m.container(before), rand.Text()

			for _, test := range []struct {
				when, reason string
				breaks       func()
			}{
				{
					"with a wrong password", "the registry " + registry.host() + " refused the credential of the project blog",
					func() { admin.changeCredential("replace", "blog", registry.host(), wrong) },
				},
				{
					"without a credential", "the project blog has no credential for " + registry.host(),
					func() { admin.changeCredential("remove", "blog", registry.host(), "") },
				},
				{"with the registry stopped", "the registry " + registry.host() + " does not answer", registry.server.Close},
			} {
				test.breaks()
				for _, args := range [][]string{{"--variable", "A=1"}, {"--image", second}} {
					r := admin.change("change", "blog/web", append(args, "--json")...)
					checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", test.reason)
					m.checkAsItWas(admin, before, container, test.when)
				}
			}
			m.checkKeepsNothing(asks.password)
			m.checkKeepsNothing(wrong)
		})
	}
}

func TestPodmanPrivateImageOnTheMachineIsRefusedToAnotherProject(t *testing.T) {
	t.Parallel()
	for name, asks := range logins() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog", "shop")
			registry := m.startPrivateRegistry(asks)
			image := registry.push("1", appImage{command: []string{"serve", "hello"}})
			admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)
			created := admin.createdApp("blog/web", "--image", image)
			if images := m.images(); len(images) != 1 {
				t.Fatalf("the machine has the images %v, want the one of the app", images)
			}

			for way, image := range map[string]string{"by its tag": image, "by its digest": created.Image} {
				t.Run(way, func(t *testing.T) {
					admin := admin.in(t)
					r := admin.createApp("shop/web", "--image", image)
					if r.exitCode != exitNotDone {
						t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
					}
					if want := "the project shop has no credential for " + registry.host(); !strings.Contains(r.stderr, want) {
						t.Errorf("printed %q, want it to say %q", r.stderr, want)
					}
				})
			}
			if left := m.traces(m.projects[1]); left != "" {
				t.Errorf("the machine has this of the other project:\n%s", left)
			}
		})
	}
}

// A copy of an image in another registry is the same image for Podman, with another digest,
// and Podman does not say which registry has which one.
func TestPodmanAppsKeepTheDigestThatTheirRegistryHas(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		order []string
		waits bool // whether the first app runs before the other one is created
	}{
		"the public image first":  {[]string{"public", "private"}, true},
		"the private image first": {[]string{"private", "public"}, true},
		"both at once":            {[]string{"public", "private"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			asks := login{password: rand.Text()}
			public, private := m.startRegistry(), m.startPrivateRegistry(asks)
			image := serving("hello")
			image.inIndex = true // as the images of Docker Hub
			images := map[string]string{"public": public.push("1", image)}
			image.inIndex, image.copied = false, true
			images["private"] = private.push("1", image)
			digests := map[string]string{"public": public.digestOf("1"), "private": private.digestOf("1")}
			admin.addRegistryCredential("blog", private.host(), "octocat", asks.password)

			watches := func(operation string) {
				t.Helper()
				if r := admin.operate("operation", "watch", operation); r.exitCode != 0 {
					t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
				}
			}
			var started []string
			for _, name := range test.order {
				operation := readJSON[appOperation](admin, "app", "create", "blog/"+name, "--image", images[name], "--no-wait")
				if test.waits {
					watches(operation.ID)
				}
				started = append(started, operation.ID)
			}
			for _, id := range started {
				watches(id)
			}
			if images := m.images(); len(images) != 1 {
				t.Fatalf("the machine has the images %v, want one for both apps", images)
			}

			apps := map[string]app{}
			for name, registry := range map[string]*registry{"public": public, "private": private} {
				created := readJSON[app](admin, "app", "show", "blog/"+name)
				_, digest, _ := strings.Cut(created.Image, "@")
				if !registry.published(digest) {
					t.Errorf("the %s registry does not have the image of its app, %s", name, created.Image)
				}
				if test.waits && digest != digests[name] {
					t.Errorf("the app of the %s registry has the digest %s, want the one of its tag, %s", name, digest, digests[name])
				}
				registry.push("1", serving("moved"))
				apps[name] = created
			}

			m.losesNameOfImage(apps["public"])
			for name, created := range apps {
				if r := admin.change("apply", "blog/"+name); r.exitCode != 0 {
					t.Errorf("app apply blog/%s exited with %d: %s", name, r.exitCode, r.stderr)
				}
				if got, err := m.fetch(created, "http://"+name+":8080"); err != nil {
					t.Fatalf("the app blog/%s does not answer: %v", name, err)
				} else if got != "hello" {
					t.Errorf("the app blog/%s answers %q, want hello", name, got)
				}
			}
			m.checkKeepsNothing(asks.password)
		})
	}
}

func TestPodmanLoginOfTheUserOfTheMachineIsNotUsed(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	asks := login{password: rand.Text()}
	registry := m.startPrivateRegistry(asks)
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	m.logins = []string{registry.host()}
	m.run("podman", "login", "--username", "octocat", "--password", asks.password, registry.host())
	m.run("podman", "pull", "--quiet", image) // so that only Nori could refuse it

	r := admin.createApp("blog/web", "--image", image)
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "the project blog has no credential for " + registry.host(); !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
}

func TestPodmanSaysWhyAPrivateImageIsNotDownloaded(t *testing.T) {
	t.Parallel()
	for name, asks := range logins() {
		t.Run("from a registry "+name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			registry := m.startPrivateRegistry(asks)
			image := registry.push("1", appImage{command: []string{"serve", "hello"}})
			fails := func(when, image, want string) {
				t.Helper()
				r := admin.createApp("blog/web", "--image", image)
				if r.exitCode != exitNotDone {
					t.Errorf("%s, app create exited with %d, want %d", when, r.exitCode, exitNotDone)
				}
				if !strings.Contains(r.stderr, want) {
					t.Errorf("%s, printed %q, want it to say %q", when, r.stderr, want)
				}
			}

			fails("without a credential", image, "the project blog has no credential for "+registry.host())
			wrong := rand.Text()
			admin.addRegistryCredential("blog", registry.host(), "octocat", wrong)
			fails("with a wrong password", image, "the registry "+registry.host()+" refused the credential of the project blog")
			m.checkKeepsNothing(wrong)
			admin.changeCredential("replace", "blog", registry.host(), asks.password)
			missing := strings.TrimSuffix(image, ":1") + ":2"
			fails("with a tag that does not exist", missing, "the image "+missing+" does not exist")
			registry.server.Close()
			fails("with the registry stopped", image, "the registry "+registry.host()+" does not answer")
		})
	}
}

func TestPodmanSaysNothingOfWhatARegistryRepeats(t *testing.T) {
	t.Parallel()
	for status, reason := range map[int]string{
		http.StatusBadRequest: "answered 400 Bad Request",
		http.StatusForbidden:  "refused the credential of the project blog",
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, agent := m.joinWithProjects("blog")
			asks := login{password: rand.Text(), repeats: status}
			registry := m.startPrivateRegistry(asks)
			image := registry.push("1", appImage{command: []string{"serve", "hello"}})
			admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)

			r := admin.createApp("blog/web", "--image", image)
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if want := "the registry " + registry.host() + " " + reason; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
			for start := range strings.Lines(startsOfLogin(asks.password)) {
				start = strings.TrimSpace(start)
				checkHides(t, "app create", r.stderr, start)
				checkHides(t, "the log of the agent", agent.stderr.String(), start)
			}
			m.checkKeepsNothing(asks.password)
		})
	}
}

func TestPodmanKeepsNothingOfACredentialWhenTheAgentIsKilled(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	asks := login{password: rand.Text()}
	registry := m.startPrivateRegistry(asks)
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)
	release := registry.hold()
	defer release()
	if r := admin.createApp("blog/web", "--image", image, "--no-wait"); r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	registry.waitForDownload()
	for line := range strings.Lines(m.findPassword(asks.password)) {
		if !strings.Contains(line, "/fd/") {
			t.Errorf("while it downloads, the machine has the password in %s", line)
		}
	}

	agent.signal(syscall.SIGKILL)
	<-agent.exited
	release()
	// Here nothing ends what the agent started, as systemd does for a service.
	waitAtMost(t, operationPatience, "Podman ends", func() bool {
		_, err := m.try("pgrep", "--full", "podman .*pull .*"+image)
		return err != nil
	})
	m.checkKeepsNothing(asks.password)
}
