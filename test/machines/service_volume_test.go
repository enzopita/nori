package main

import (
	"strings"
	"testing"
)

// databaseImage is a database from Docker Hub that needs no configuration, and
// newDatabaseImage is a newer version. Both declare a volume for /data, and write their
// data there when they stop.
const (
	databaseImage    = "redis:8.2-alpine"
	newDatabaseImage = "redis:8.4-alpine"
)

// inApp runs a program in the container of an app, and returns what it printed.
func (m *machine) inApp(t *testing.T, app listedApp, command string) string {
	t.Helper()
	return strings.TrimSpace(m.must(t, "sudo -iu nori podman exec nori-app-"+app.ID+" "+command))
}

// waitForAnswer waits until a program in the container of an app, which can be
// starting, prints something.
func (m *machine) waitForAnswer(t *testing.T, app listedApp, command, want string) {
	t.Helper()
	waitUntil(t, "the app "+app.ID+" on "+m.system+" answers "+want, func() bool {
		return strings.TrimSpace(m.run(t, "sudo -iu nori podman exec nori-app-"+app.ID+" "+command).stdout) == want
	})
}

func TestVolumesKeepTheirData(t *testing.T) {
	home := machines[0]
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
	home.must(t, "nori project create blog && nori project create shop")
	databases, readers := map[*machine]*listedApp{}, map[*machine]*listedApp{}
	for _, m := range machines {
		databases[m], readers[m] = &listedApp{}, &listedApp{}
	}
	const askDatabase, askFile = "redis-cli get greeting", "cat /shared/greeting"

	step(t, "of a database whose document has no volume", func(t *testing.T, m *machine) {
		said := m.must(t, m.create("db", databaseImage))
		if want := "Created the volume " + m.system + "-db-data for /data, where the image keeps data\n"; !strings.Contains(said, want) {
			t.Errorf("creating the app printed %q, want it to say %q", said, want)
		}
		*databases[m] = m.app(t, "db")
		m.waitForAnswer(t, *databases[m], "redis-cli set greeting "+m.system, "OK")
		m.must(t, userSystemctl+"restart nori-app-"+databases[m].ID)
		m.waitForAnswer(t, *databases[m], askDatabase, m.system)
	})
	step(t, "through a new version of the image", func(t *testing.T, m *machine) {
		m.must(t, m.change("db", "--image "+newDatabaseImage))
		if now := m.app(t, "db"); now.Image == databases[m].Image {
			t.Errorf("the database still has the image %s", now.Image)
		}
		m.waitForAnswer(t, *databases[m], askDatabase, m.system)
	})
	step(t, "after going back", func(t *testing.T, m *machine) {
		if r := m.run(t, m.change("db", "--image "+endsAtOnce+" --ready-timeout 15s")); r.exitCode != notDone {
			t.Errorf("a change that does not work exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
		}
		m.waitForAnswer(t, *databases[m], askDatabase, m.system)
	})
	step(t, "after someone goes back to an older revision", func(t *testing.T, m *machine) {
		m.must(t, m.change("db", "-e CHANGED=1"))
		m.must(t, "nori app go-back blog/"+m.system+"-db 2") // the first one with the newer image
		if r := m.run(t, "sudo -iu nori podman exec nori-app-"+databases[m].ID+" printenv CHANGED"); r.exitCode == 0 {
			t.Errorf("the database still has the variable of the newer revision: %s", r.stdout)
		}
		m.waitForAnswer(t, *databases[m], askDatabase, m.system)
	})
	step(t, "shared by the apps of one project", func(t *testing.T, m *machine) {
		volume := " --volume " + m.system + "-shared:/shared"
		m.must(t, m.create("writer", webImage)+volume)
		m.must(t, m.create("reader", webImage)+volume)
		m.must(t, strings.Replace(m.create("reader", webImage), "blog/", "shop/", 1)+volume)
		m.inApp(t, m.app(t, "writer"), "sh -c 'echo "+m.system+" >/shared/greeting'")
		*readers[m] = m.app(t, "reader")
		if got := m.inApp(t, *readers[m], askFile); got != m.system {
			t.Errorf("another app of the project reads %q, want %q", got, m.system)
		}
		outsider := answerOf[listedApp](t, m, "app show shop/"+m.system+"-reader")
		if r := m.run(t, "sudo -iu nori podman exec nori-app-"+outsider.ID+" "+askFile); r.exitCode == 0 {
			t.Errorf("an app of another project reads %q", r.stdout)
		}
	})
	t.Run("on one machine", func(t *testing.T) {
		other := machines[1]
		const refused = 1
		r := home.run(t, other.create("late", webImage)+" --volume "+home.system+"-shared:/shared")
		if r.exitCode != refused {
			t.Errorf("an app on another machine exited with %d, want %d: %s", r.exitCode, refused, r.stderr)
		}
		if want := "is on the machine " + home.system; !strings.Contains(r.stderr, want) {
			t.Errorf("an app on another machine printed %q, want it to say %q", r.stderr, want)
		}
	})
	step(t, "after the machine starts again", func(t *testing.T, m *machine) {
		m.restart(t)
		m.waitForAnswer(t, *databases[m], askDatabase, m.system)
		m.waitForAnswer(t, *readers[m], askFile, m.system)
	})
}
