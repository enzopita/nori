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

func TestPodmanAppRestartsWithoutTheRegistryAndTheCredential(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	asks := login{password: rand.Text()}
	registry := m.startPrivateRegistry(asks)
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	admin.addRegistryCredential("blog", registry.host(), "octocat", asks.password)
	created := admin.createdApp("blog/web", "--image", image)
	before := m.inspect(created, "{{.Id}}")

	if r := admin.nori("", "registry", "remove", "blog", registry.host()); r.exitCode != 0 {
		t.Fatalf("registry remove exited with %d: %s", r.exitCode, r.stderr)
	}
	registry.server.Close()
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	if after := m.inspect(created, "{{.Id}}"); after == before {
		t.Errorf("the app still has the container %s", before)
	}
	if state := m.inspect(created, "{{.State.Status}}"); state != "running" {
		t.Errorf("the container of the app is %s, want running", state)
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
				r := admin.createApp("shop/web", "--image", image)
				if r.exitCode != exitNotDone {
					t.Errorf("%s, app create exited with %d, want %d", way, r.exitCode, exitNotDone)
				}
				if want := "the project shop has no credential for " + registry.host(); !strings.Contains(r.stderr, want) {
					t.Errorf("%s, printed %q, want it to say %q", way, r.stderr, want)
				}
			}
			if left := m.traces(m.projects[1]); left != "" {
				t.Errorf("the machine has this of the other project:\n%s", left)
			}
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
	m.run("podman", "login", "--username", "octocat", "--password", asks.password, registry.host())
	t.Cleanup(func() {
		if _, err := m.try("podman", "logout", registry.host()); err != nil {
			t.Error(err)
		}
	})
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
			if r := admin.nori(asks.password, "registry", "replace", "blog", registry.host()); r.exitCode != 0 {
				t.Fatalf("registry replace exited with %d: %s", r.exitCode, r.stderr)
			}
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
	waitUntil(t, "Podman downloads", registry.makesWait)
	for line := range strings.Lines(m.findPassword(asks.password)) {
		if !strings.Contains(line, "/fd/") {
			t.Errorf("while it downloads, the machine has the password in %s", line)
		}
	}

	agent.signal(syscall.SIGKILL)
	<-agent.exited
	release()
	// Here nothing ends what the agent started, as systemd does for a service.
	waitUntil(t, "Podman ends", func() bool {
		_, err := m.try("pgrep", "--full", "podman .*pull .*"+image)
		return err != nil
	})
	m.checkKeepsNothing(asks.password)
}
