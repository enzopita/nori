package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The store that a test can damage, the good copy of it, and the damaged one that a person
// keeps. They are apart from the store that the other tests use.
const (
	ownStore     = "/home/nori/own-store"
	goodStore    = ownStore + ".good"
	damagedStore = ownStore + ".damaged"
	storeConfig  = "/home/nori/.config/containers/storage.conf"
)

// What Nori says of a database that is damaged, and of volumes that Podman does not know.
const (
	seeGuide    = "See “If Podman reports database damage” in the Nori guide."
	saysDamaged = "Podman reports database damage. " + seeGuide
	saysLost    = "the machine has volumes whose project Podman does not know anymore, so nothing was changed: "
)

// stopsPodman ends everything of the user nori that uses the store: the agent, the units of
// the apps, and the process that keeps the namespaces of Podman. It also deletes the file
// with the number of that process: with a damaged database, no command of Podman ever does,
// and every later one fails because it cannot join the namespaces of a process that is gone.
// A unit often ends with an error here, and Nori calls an app stopped only if its unit did
// not fail, so systemd forgets those errors.
const stopsPodman = userSystemctl + `stop nori-agent 'nori-app-*' nori-shared-network
` + userSystemctl + `reset-failed nori-agent 'nori-app-*' nori-shared-network
sudo pkill --uid nori --exact catatonit
while sudo pgrep --uid nori --exact 'conmon|podman|catatonit' >/dev/null; do sleep 0.2; done
sudo rm -f /run/user/$(id -u nori)/libpod/tmp/pause.pid`

// usesOwnStore gives the user nori a new store until the test ends, also for the units of
// the apps. It comes before install, so that the store is still there while that cleans up.
func (m *machine) usesOwnStore(t *testing.T) {
	t.Helper()
	remove := "sudo rm -rf " + strings.Join([]string{ownStore, goodStore, damagedStore, storeConfig}, " ")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		r, err := m.execute(ctx, stopsPodman+"\n"+remove, nil, nil)
		if err != nil {
			t.Errorf("cannot ask %s to remove its own store: %v", m.system, err)
			return
		}
		if r.exitCode != 0 {
			t.Errorf("cannot remove the own store of %s: exit code %d: %s", m.system, r.exitCode, r.stderr)
		}
	})
	m.must(t, stopsPodman+"\n"+remove+`
sudo -iu nori sh -c 'mkdir -p .config/containers && cat >`+storeConfig+`' <<END
[storage]
driver = "overlay"
graphroot = "`+ownStore+`"
runroot = "/run/user/$(id -u nori)/own-store"
END`)
	if got := strings.TrimSpace(m.must(t, "sudo -iu nori podman info --format {{.Store.GraphRoot}}")); got != ownStore {
		t.Fatalf("Podman uses the store %s, want %s", got, ownStore)
	}
}

// damages writes over the page where the database of the own store begins its list of
// containers, and over nothing else.
func (m *machine) damages(t *testing.T) {
	t.Helper()
	r := m.runWith(t, "sudo python3 -I - "+ownStore+"/db.sql", strings.NewReader(`
import sqlite3, sys
path = sys.argv[1]
database = sqlite3.connect("file:" + path + "?mode=ro", uri=True)
size, = database.execute("PRAGMA page_size").fetchone()
page, = database.execute("SELECT rootpage FROM sqlite_master WHERE name = 'ContainerConfig'").fetchone()
database.close()
with open(path, "r+b") as file:
    file.seek((page - 1) * size)
    file.write(b"\xff" * size)
`), nil)
	if r.exitCode != 0 {
		t.Fatalf("cannot damage the database: %s", r.stderr)
	}
}

// shownApp is an app with what the machine says beside its state.
type shownApp struct {
	State  string `json:"state"`
	Reason string `json:"state_reason"`
	Drift  []struct {
		Kind string `json:"kind"`
	} `json:"drift"`
}

func (m *machine) shown(t *testing.T, name string) shownApp {
	t.Helper()
	return answerOf[shownApp](t, m, "app show blog/"+m.system+"-"+name)
}

// checkDamaged checks what nori doctor and the list of the apps say of a damaged database,
// and that the machine is still online.
func (i *installation) checkDamaged(t *testing.T, m *machine) {
	t.Helper()
	want := problem{
		"podman", "Podman reports that its database is damaged (database disk image is malformed).",
		"Do not move db.sql or recreate volumes. " + strings.TrimSuffix(seeGuide, ".") + " before restarting apps.",
	}
	if found := m.problems(t, "nori"); !slices.Equal(found, []problem{want}) {
		t.Errorf("nori doctor found %+v, want only %+v", found, want)
	}
	if r := m.nori(t, "doctor"); r.exitCode != notReady {
		t.Errorf("nori doctor exited with %d, want %d: %s", r.exitCode, notReady, r.stderr)
	}
	if list := m.must(t, "nori app list"); !strings.Contains(list, " — "+saysDamaged) {
		t.Errorf("app list does not say %q:\n%s", saysDamaged, list)
	}
	if !i.isListed(t, m, true) {
		t.Error("the machine is not online, although its agent answers")
	}
}

// refuses checks that a command fails because of something, once.
func (m *machine) refuses(t *testing.T, command, reason string) {
	t.Helper()
	r := m.run(t, command)
	if r.exitCode != notDone {
		t.Errorf("%s exited with %d, want %d: %s", command, r.exitCode, notDone, r.stderr)
	}
	if got := strings.Count(r.stderr, reason); got != 1 {
		t.Errorf("%s says %d times that %s, want once:\n%s", command, got, reason, r.stderr)
	}
}

// registered is what Podman knows of its volumes, and who has the folder of each one. A
// backup has to bring back all of it.
func (m *machine) registered(t *testing.T) string {
	t.Helper()
	return m.must(t, `sudo -iu nori podman volume inspect --all --format '{{.Name}} {{json .Labels}}' | sort
sudo sh -c "cd `+ownStore+`/volumes && stat --format '%n %u:%g %a' */_data"
sudo -iu nori podman ps --all --format '{{.Names}}' --filter name=by-hand`)
}

// volumeFolders returns the names of the folders of the volumes, whatever Podman lists.
func (m *machine) volumeFolders(t *testing.T) []string {
	t.Helper()
	return strings.Fields(m.must(t, "sudo ls "+ownStore+"/volumes"))
}

// saves writes a record in a database, and makes it write that on the disk.
func (m *machine) saves(t *testing.T, app listedApp, key string) {
	t.Helper()
	m.waitForAnswer(t, app, "redis-cli set "+key+" "+m.system, "OK")
	if got := m.inApp(t, app, "redis-cli save"); got != "OK" {
		t.Errorf("the app %s cannot save: %s", app.ID, got)
	}
}

// On each system, Podman and systemd are what say that the database is damaged, and what the
// apps do then. The test damages a store of its own.
func TestDamagedDatabaseOfPodman(t *testing.T) {
	stepOnEach(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	for _, m := range machines {
		m.usesOwnStore(t)
	}
	i := install(t, machines[0], machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	machines[0].must(t, "nori project create blog")

	// The database begins as root and gives its folder to another user, and goes on without
	// saving if it cannot. The writer is never root, and ends if it cannot write.
	databases, writers, good := map[*machine]*listedApp{}, map[*machine]*listedApp{}, map[*machine]*string{}
	for _, m := range machines {
		databases[m], writers[m], good[m] = &listedApp{}, &listedApp{}, new(string)
	}
	stepOnEach(t, "after a backup of all of it", func(t *testing.T, m *machine) {
		m.must(t, m.create("web", webImage))
		m.must(t, m.create("db", databaseImage))
		m.must(t, m.create("writer", databaseImage)+" --user redis -- redis-server --appendonly yes")
		m.must(t, m.create("gone", webImage)+" --volume "+m.system+"-unused:/unused")
		m.must(t, "nori app remove --yes blog/"+m.system+"-gone")
		m.must(t, "sudo -iu nori podman create --name by-hand docker.io/library/"+webImage)
		*databases[m], *writers[m] = m.app(t, "db"), m.app(t, "writer")
		m.saves(t, *databases[m], "old")
		m.saves(t, *writers[m], "old")

		*good[m] = m.registered(t)
		m.must(t, stopsPodman+"\nsudo cp --archive "+ownStore+" "+goodStore)
		m.must(t, userSystemctl+"start 'nori-app-"+m.app(t, "web").ID+"' nori-app-"+databases[m].ID+" nori-app-"+writers[m].ID+" nori-agent")
		i.waitForMachine(t, m, true)
		for _, name := range []string{"web", "db", "writer"} {
			waitUntil(t, "the app "+name+" runs", func() bool { return m.app(t, name).State == "running" })
		}
	})
	stepOnEach(t, "while the apps run", func(t *testing.T, m *machine) {
		service := "nori-app-" + databases[m].ID
		process := m.property(t, service, "MainPID")
		m.damages(t)

		i.checkDamaged(t, m)
		now := m.shown(t, "db")
		if now.State != "unknown" {
			t.Errorf("the app is %s, want unknown", now.State)
		}
		if now.Reason != "podman-database-damaged" {
			t.Errorf("the app has the reason %q, want podman-database-damaged", now.Reason)
		}
		if len(now.Drift) != 0 {
			t.Errorf("the app has the drift %+v, want none", now.Drift)
		}
		m.refuses(t, "nori app restart blog/"+m.system+"-db", saysDamaged)
		if now := m.property(t, service, "MainPID"); now != process {
			t.Errorf("after a restart that was refused, the container of the app has the process %s, want %s", now, process)
		}
		m.refuses(t, m.create("late", webImage), saysDamaged)
		m.must(t, "nori app stop blog/"+m.system+"-web")
		shown := m.shown(t, "web")
		if shown.State != "stopped" {
			t.Errorf("the app that someone stopped is %s, want stopped", shown.State)
		}
		if shown.Reason != "" {
			t.Errorf("the app that someone stopped has the reason %q, want none", shown.Reason)
		}
	})
	stepOnEach(t, "the machine starts again", func(t *testing.T, m *machine) { m.restart(t) }) // the one of the server too
	stepOnEach(t, "after the machine started again", func(t *testing.T, m *machine) {
		m.settle(t) // nori doctor also says that the clock is not right yet
		waitUntil(t, "the server answers", func() bool { return m.run(t, "nori whoami").exitCode == 0 })
		i.waitForMachine(t, m, true)
		waitUntil(t, "systemd tries again to start an app", func() bool { return m.shown(t, "db").State == "restarting" })
		i.checkDamaged(t, m)
		now := m.shown(t, "db")
		if now.Reason != "podman-database-damaged" {
			t.Errorf("the app has the reason %q, want podman-database-damaged", now.Reason)
		}
		if len(now.Drift) != 0 {
			t.Errorf("the app has the drift %+v, want none", now.Drift)
		}
		shown := m.shown(t, "web")
		if shown.State != "stopped" {
			t.Errorf("the app that someone stopped is %s, want stopped", shown.State)
		}
		if shown.Reason != "" {
			t.Errorf("the app that someone stopped has the reason %q, want none", shown.Reason)
		}
		m.refuses(t, m.create("late", webImage), saysDamaged)
		m.refuses(t, "nori volume delete --yes blog/"+m.system+"-unused", saysDamaged)
	})
	stepOnEach(t, "on a restored copy, as the guide says", func(t *testing.T, m *machine) {
		m.must(t, stopsPodman+"\nsudo mv "+ownStore+" "+damagedStore+" && sudo cp --archive "+goodStore+" "+ownStore)
		if now := m.registered(t); now != *good[m] {
			t.Errorf("Podman has these volumes and containers:\n%s\nwant the ones from before:\n%s", now, *good[m])
		}
		if r := m.nori(t, "doctor"); r.exitCode != 0 {
			t.Errorf("nori doctor exited with %d: %s", r.exitCode, r.stderr)
		}
		for _, app := range []listedApp{*databases[m], *writers[m]} { // one at a time
			service := "nori-app-" + app.ID
			m.must(t, userSystemctl+"start "+service)
			m.waitForAnswer(t, app, "redis-cli get old", m.system)
			m.saves(t, app, "new")
			m.must(t, userSystemctl+"restart "+service)
			m.waitForAnswer(t, app, "redis-cli get new", m.system)
			m.waitForAnswer(t, app, "redis-cli get old", m.system)
		}
		m.must(t, userSystemctl+"start nori-agent")
		i.waitForMachine(t, m, true)
		for name, state := range map[string]string{"db": "running", "writer": "running", "web": "stopped"} {
			waitUntil(t, "the app "+name+" is "+state, func() bool { return m.shown(t, name).State == state })
			now := m.shown(t, name)
			if now.Reason != "" {
				t.Errorf("the app %s has the reason %q, want none", name, now.Reason)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app %s has the drift %+v, want none", name, now.Drift)
			}
		}
		for name, app := range map[string]listedApp{"db": *databases[m], "writer": *writers[m]} {
			m.must(t, m.change(name, "-e CHANGED=1"))
			m.waitForAnswer(t, app, "redis-cli get new", m.system)
			m.saves(t, app, "newest")
		}
		m.must(t, m.create("late", webImage))
	})
	stepOnEach(t, "with a new database", func(t *testing.T, m *machine) {
		before := m.volumeFolders(t)
		m.must(t, stopsPodman+"\nsudo mv "+ownStore+"/db.sql "+ownStore+"/db.sql.away")
		m.must(t, userSystemctl+"start nori-app-"+databases[m].ID+" nori-agent") // which brings its volume back
		i.waitForMachine(t, m, true)

		m.refuses(t, "nori volume delete --yes blog/"+m.system+"-unused", saysLost)
		m.refuses(t, m.create("later", webImage), saysLost)
		m.refuses(t, "nori app apply blog/"+m.system+"-writer", saysLost)
		// Nothing started this app since Podman stopped, and that drift comes first.
		changed := m.run(t, m.change("writer", "-e CHANGED=2"))
		if changed.exitCode != conflict {
			t.Errorf("app change exited with %d, want %d: %s", changed.exitCode, conflict, changed.stderr)
		}
		if want := "nori app apply blog/" + m.system + "-writer"; !strings.Contains(changed.stderr, want) {
			t.Errorf("app change printed %q, want it to say %q", changed.stderr, want)
		}
		if now := m.volumeFolders(t); !slices.Equal(now, before) {
			t.Errorf("the machine has the volumes %v, want %v", now, before)
		}
	})
	t.Run("with a new database, the project stays", func(t *testing.T) {
		before := map[*machine][]string{}
		for _, m := range machines {
			before[m] = m.volumeFolders(t)
		}
		r := machines[0].run(t, "nori project remove --yes --delete-volumes blog")
		if r.exitCode != notDone {
			t.Errorf("project remove exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
		}
		if !strings.Contains(r.stderr, saysLost) {
			t.Errorf("project remove printed %q, want it to say %q", r.stderr, saysLost)
		}
		for _, m := range machines {
			if now := m.volumeFolders(t); !slices.Equal(now, before[m]) {
				t.Errorf("%s has the volumes %v, want %v", m.system, now, before[m])
			}
		}
	})
	stepOnEach(t, "with the database from before", func(t *testing.T, m *machine) {
		m.must(t, stopsPodman+fmt.Sprintf("\nsudo mv %s/db.sql.away %[1]s/db.sql", ownStore))
		m.must(t, userSystemctl+"start nori-agent")
		i.waitForMachine(t, m, true)
	})
	t.Run("the project is removed", func(t *testing.T) {
		machines[0].must(t, "nori project remove --yes --delete-volumes blog")
		for _, m := range machines {
			if left := m.volumeFolders(t); len(left) != 0 {
				t.Errorf("%s still has the volumes %v", m.system, left)
			}
		}
	})
}
