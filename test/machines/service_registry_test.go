package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// privateRegistry is a registry that gives its images only to who logs in. It is a
// container on one of the machines.
type privateRegistry struct {
	home     *machine
	host     string // how the name of an image says that it is there
	password string // of the user octocat, whose credential Nori has
}

// startPrivateRegistry starts a registry on a machine, with the image owner/site:1,
// which each of these machines can download.
func startPrivateRegistry(t *testing.T, home *machine, on []*machine) *privateRegistry {
	t.Helper()
	r := &privateRegistry{home: home, host: home.private + ":5000", password: rand.Text()}
	builder := rand.Text() // of the one who pushes, whose password stays in the log of sudo
	var users strings.Builder
	for user, password := range map[string]string{"octocat": r.password, "builder": builder} {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&users, "%s:%s\n", user, hash)
	}
	const directory = "/home/nori/.config/containers/registries.conf.d"
	const settings = directory + "/tests.conf"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if t.Failed() {
			said, err := home.execute(ctx, "sudo -iu nori podman logs registry 2>&1 | tail -n 30", nil, nil)
			t.Logf("the log of the registry, with the error %v:\n%s", err, said.stdout)
		}
		if err := atOnce(on, func(m *machine) error {
			_, err := m.execute(ctx, "sudo rm -f "+settings, nil, nil)
			return err
		}); err != nil {
			t.Error(err)
		}
	})
	for _, m := range on {
		m.must(t, fmt.Sprintf(`printf '[[registry]]\nlocation = %q\ninsecure = true\n' | sudo -u nori sh -c 'mkdir -p %s && cat >%s'`, r.host, directory, settings))
	}
	// In the network that Podman chooses by itself, this machine would not reach the
	// container by its private address, because the container has that address too.
	home.must(t, "sudo -iu nori podman run --detach --name registry --network bridge --publish "+r.host+":5000"+
		" --env REGISTRY_AUTH=htpasswd --env REGISTRY_AUTH_HTPASSWD_REALM=tests --env REGISTRY_AUTH_HTPASSWD_PATH=/users"+
		" --entrypoint sh docker.io/library/registry:2 -c 'echo "+base64.StdEncoding.EncodeToString([]byte(users.String()))+
		" | base64 -d >/users; exec registry serve /etc/docker/registry/config.yml'")
	waitUntil(t, "the registry answers", func() bool {
		return home.run(t, "curl --silent --output /dev/null --write-out '%{http_code}' http://"+r.host+"/v2/").stdout == "401"
	})
	home.must(t, "sudo -iu nori podman pull --quiet docker.io/library/"+webImage+
		" && sudo -iu nori podman push --quiet --creds builder:"+builder+" docker.io/library/"+webImage+" "+r.host+"/owner/site:1")
	return r
}

// findPassword lists where a machine has the start of the password of octocat, as it
// is or as a registry receives it: files of the user nori and temporary ones, processes
// with their open files in memory, and the log. What repeats a password can cut it.
func (m *machine) findPassword(t *testing.T, password string) string {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte("octocat:" + password[:4]))
	return m.findTexts(t, password[:12], encoded)
}

// findTexts lists where a machine has one of these texts, as findPassword says.
func (m *machine) findTexts(t *testing.T, texts ...string) string {
	t.Helper()
	// In an argument, the search would find itself.
	r := m.runWith(t, `cat >patterns && sudo sh -c '
grep -rlsF --devices=skip --exclude-dir=overlay --exclude-dir=volumes -f patterns /home/nori /run/user /tmp /var/tmp /etc
for process in /proc/[0-9]*; do
	grep -lsF -f patterns $process/environ $process/cmdline
	for file in $process/fd/*; do
		case "$(readlink $file)" in /memfd:*) grep -lsF -f patterns $file ;; esac
	done
done
journalctl --no-pager --output export | grep -qF -f patterns && echo the journal
true'; rm patterns`, strings.NewReader(strings.Join(texts, "\n")+"\n"), nil)
	if r.exitCode != 0 {
		t.Fatalf("looking for these texts exited with %d: %s", r.exitCode, r.stderr)
	}
	return r.stdout
}

func (m *machine) checkKeepsNothing(t *testing.T, password string) {
	t.Helper()
	if found := m.findPassword(t, password); found != "" {
		t.Errorf("%s has the password here:\n%s", m.system, found)
	}
}

// checkOnlyNewHave checks that a machine has the password only in processes that
// started with the agent that runs now, or after it. The credential comes again with
// the permission to go on with an operation.
func (m *machine) checkOnlyNewHave(t *testing.T, password string) {
	t.Helper()
	// When a process started, as Linux counts it: field 22, or nothing if it ended.
	startOf := func(process string) int {
		start, err := strconv.Atoi(strings.TrimSpace(m.run(t, "cut -d ' ' -f 22 /proc/"+process+"/stat").stdout))
		if err != nil {
			return math.MaxInt
		}
		return start
	}
	agent := startOf(m.property(t, "nori-agent", "MainPID"))
	for place := range strings.Lines(m.findPassword(t, password)) {
		path, ofProcess := strings.CutPrefix(place, "/proc/")
		process, _, _ := strings.Cut(path, "/")
		if !ofProcess || startOf(process) < agent {
			t.Errorf("%s still has the password in %s", m.system, place)
		}
	}
}

func TestPrivateImagesLeaveNoCredentialOnTheMachines(t *testing.T) {
	home := machines[0]
	// Every system has a kernel, a systemd and a Podman of its own.
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	registry := startPrivateRegistry(t, home, machines)
	image := registry.host + "/owner/site:1"
	home.must(t, "nori project create blog && nori project create shop")
	if r := home.runWith(t, "nori registry add blog "+registry.host+" --user octocat", strings.NewReader(registry.password), nil); r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}

	step(t, "create", func(t *testing.T, m *machine) {
		m.must(t, m.create("site", image))
		if state := m.app(t, "site").State; state != "running" {
			t.Errorf("the app is %s, want running", state)
		}
		m.checkKeepsNothing(t, registry.password)
	})
	step(t, "refused to another project", func(t *testing.T, m *machine) {
		r := m.run(t, strings.Replace(m.create("site", image), "blog/", "shop/", 1))
		if r.exitCode != notDone {
			t.Errorf("app create exited with %d, want %d", r.exitCode, notDone)
		}
		if want := "the project shop has no credential for " + registry.host; !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
	})

	home.must(t, "sudo -iu nori podman pause registry") // it takes connections, and answers nothing
	late := map[*machine]*startedOperation{}
	for _, m := range machines {
		late[m] = &startedOperation{}
	}
	step(t, "when the agent is killed while it downloads", func(t *testing.T, m *machine) {
		*late[m] = answerOf[startedOperation](t, m, strings.TrimPrefix(m.create("late", image), "nori ")+" --no-wait")
		waitUntil(t, "Podman of "+m.system+" has the credential", func() bool {
			return strings.Contains(m.findPassword(t, registry.password), "/fd/")
		})
		before := m.property(t, "nori-agent", "MainPID")
		m.must(t, userSystemctl+"kill --kill-whom=main --signal=KILL nori-agent")
		waitUntil(t, "the agent of "+m.system+" starts again", func() bool {
			return m.property(t, "nori-agent", "ActiveState") == "active" && m.property(t, "nori-agent", "MainPID") != before
		})
		m.checkOnlyNewHave(t, registry.password)
	})

	home.must(t, "sudo -iu nori podman unpause registry && sudo -iu nori podman rm --force --time 0 registry && nori registry remove blog "+registry.host)
	step(t, "without the registry", func(t *testing.T, m *machine) {
		i.waitForMachine(t, m, true)
		r := m.run(t, m.create("other", image))
		if r.exitCode != notDone {
			t.Errorf("app create exited with %d, want %d", r.exitCode, notDone)
		}
		if want := "the registry " + registry.host + " does not answer"; !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
		m.run(t, "nori operation watch "+late[m].ID) // the download can still have worked
		m.checkKeepsNothing(t, registry.password)
	})
	site := map[*machine]string{}
	for _, m := range machines {
		site[m] = m.app(t, "site").ID
	}
	step(t, "after a restart without the registry and the credential", func(t *testing.T, m *machine) {
		m.restart(t)
		waitUntil(t, "the app runs on "+m.system, func() bool {
			return m.property(t, "nori-app-"+site[m], "ActiveState") == "active"
		})
		m.checkKeepsNothing(t, registry.password)
	})
	for _, m := range machines {
		i.waitForMachine(t, m, true)
		if state := m.app(t, "site").State; state != "running" {
			t.Errorf("the app on %s is %s, want running", m.system, state)
		}
	}
}

// damageCredentials changes the credentials of the server, so that it cannot read them.
const damageCredentials = `import sqlite3
data = sqlite3.connect("` + serverData + `/nori.db")
data.execute("UPDATE registry_credentials SET sealed_password = zeroblob(1)")
data.commit()
`

// An agent that downloads the image of an app again asks the server for the credential, which
// takes only a moment. So the server cannot read it here, until each failure is over.
func TestDownloadWaitsForItsCredentialThroughAnyFailure(t *testing.T) {
	home, on := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := interrupts(t, home, on)
	registry := startPrivateRegistry(t, home, pair)
	givePassword := func(t *testing.T, command string) {
		t.Helper()
		if r := home.runWith(t, "nori registry "+command, strings.NewReader(registry.password), nil); r.exitCode != 0 {
			t.Fatalf("registry %s exited with %d: %s", command, r.exitCode, r.stderr)
		}
	}
	givePassword(t, "add blog "+registry.host+" --user octocat")
	home.must(t, on.create("web", registry.host+"/owner/site:1"))
	before := on.app(t, "web")

	for _, fails := range []failure{i.serverFails(), i.agentFails(), i.connectionFails()} {
		t.Run(fails.name+" fails", func(t *testing.T) {
			i.waitForMachine(t, on, true)
			on.must(t, "sudo -iu nori sh -c 'podman untag $(podman image inspect --format {{.Id}} "+before.Image+")'")
			home.must(t, userSystemctl+"stop nori-server")
			if r := home.runWith(t, "sudo -iu nori python3 -", strings.NewReader(damageCredentials), nil); r.exitCode != 0 {
				t.Fatal(r.stderr)
			}
			home.must(t, userSystemctl+"start nori-server")
			waitUntil(t, "the server answers", func() bool { return home.run(t, "nori whoami").exitCode == 0 })
			i.waitForMachine(t, on, true)

			started := answerOf[listedOperation](t, home, "app apply blog/"+on.system+"-web --no-wait")
			waitUntil(t, "the operation waits for the credential", func() bool { return i.operation(t, started.ID).Reason != "" })
			fails.begin(t)
			if fails.cuts {
				i.waitUntilUnknown(t, started)
			}
			fails.end(t)
			i.waitForMachine(t, on, true)
			givePassword(t, "replace blog "+registry.host)

			i.wantEnd(t, started, "succeeded")
			if now := on.app(t, "web").Image; now != before.Image {
				t.Errorf("the app has the image %s, want %s as before", now, before.Image)
			}
			on.checkKeepsNothing(t, registry.password)
		})
	}
}
