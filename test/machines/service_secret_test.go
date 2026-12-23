package main

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

// findSecret lists where a machine has the value of a secret, besides where Podman, and
// crun, which it starts containers with, keep what they need for the containers of the
// user nori, and the memory of the app.
func (m *machine) findSecret(t *testing.T, value string) string {
	t.Helper()
	var found []string
	for place := range strings.Lines(m.findTexts(t, value, strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(value)), "="))) {
		place = strings.TrimSpace(place)
		ofPodman := strings.HasPrefix(place, "/home/nori/.local/share/containers/") ||
			strings.HasPrefix(place, "/run/user/") && (strings.Contains(place, "/containers/") || strings.Contains(place, "/crun/"))
		ofApp := strings.HasPrefix(place, "/proc/") && strings.HasSuffix(place, "/environ")
		if !ofPodman && !ofApp {
			found = append(found, place)
		}
	}
	return strings.Join(found, "\n")
}

func TestSecretsReachOnlyTheirApp(t *testing.T) {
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
	home.must(t, "nori project create blog")
	value := rand.Text()
	if r := home.runWith(t, "nori secret create blog/PASSWORD", strings.NewReader(value), nil); r.exitCode != 0 {
		t.Fatalf("secret create exited with %d: %s", r.exitCode, r.stderr)
	}

	received := func(t *testing.T, m *machine, id string) {
		t.Helper()
		inApp := "sudo -iu nori podman exec nori-app-" + id + " "
		if got, want := m.must(t, inApp+"printenv URL"), "db://me:"+value+"@db\n"; got != want {
			t.Errorf("the app received a variable of %d bytes, want %d", len(got), len(want))
		}
		if got := m.must(t, inApp+"cat /run/secrets/password"); got != value {
			t.Errorf("the app received a file of %d bytes, want %d", len(got), len(value))
		}
		if got, want := m.must(t, inApp+"stat -c '%u %g %a' /run/secrets/password"), "101 101 400\n"; got != want {
			t.Errorf("the file is of %q, want %q", got, want)
		}
		if found := m.findSecret(t, value); found != "" {
			t.Errorf("%s has the secret here:\n%s", m.system, found)
		}
	}
	step(t, "create", func(t *testing.T, m *machine) {
		m.must(t, m.create("web", webImage)+" -e 'URL=db://me:${PASSWORD}@db' --secret-file PASSWORD:/run/secrets/password:user=101,group=101,mode=0400")
		received(t, m, m.app(t, "web").ID)
	})
	step(t, "after a restart of the machine", func(t *testing.T, m *machine) {
		id := m.app(t, "web").ID
		if m == home {
			return // the others need its server
		}
		m.restart(t)
		waitUntil(t, "the app runs on "+m.system, func() bool {
			return m.property(t, "nori-app-"+id, "ActiveState") == "active"
		})
		received(t, m, id)
	})
	for _, m := range machines {
		i.waitForMachine(t, m, true)
	}
	if r := home.run(t, "nori secret delete blog/PASSWORD --yes"); r.exitCode != conflict {
		t.Errorf("deleting the secret of these apps exited with %d, want %d: %s", r.exitCode, conflict, r.stderr)
	}
	step(t, "remove", func(t *testing.T, m *machine) {
		m.must(t, "nori app remove blog/"+m.system+"-web --yes")
		if found := m.findTexts(t, value); found != "" {
			t.Errorf("without the app, %s has the secret here:\n%s", m.system, found)
		}
	})
	home.must(t, "nori secret delete blog/PASSWORD --yes")
}
