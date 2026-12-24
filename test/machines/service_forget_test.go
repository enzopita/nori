package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// forgets forgets the machine that is off, which cannot be removed because of these
// things, and checks that nothing of the projects is there anymore.
func (i *interrupted) forgets(t *testing.T, things ...string) {
	t.Helper()
	refused := i.home.run(t, "nori machine remove "+i.on.system)
	if refused.exitCode != conflict {
		t.Errorf("machine remove exited with %d, want %d: %s", refused.exitCode, conflict, refused.stderr)
	}
	forgot := i.home.must(t, "nori machine forget "+i.on.system+" --yes")
	for _, thing := range things {
		if !strings.Contains(refused.stderr, thing) {
			t.Errorf("machine remove printed %q, want it to say %q", refused.stderr, thing)
		}
		if !strings.Contains(forgot, thing) {
			t.Errorf("machine forget printed %q, want it to say %q", forgot, thing)
		}
	}
	if left := i.machines(t); len(left) != 1 {
		t.Fatalf("the server has the machines %+v, want one", left)
	} else if left[0].Name != i.home.system {
		t.Errorf("the server has the machine %s, want %s", left[0].Name, i.home.system)
	}
}

// comesBack turns the forgotten machine on, whose agent is refused, and joins it again.
// Its app with this ID runs all the time, and is unmanaged.
func (i *interrupted) comesBack(t *testing.T, appID string) {
	t.Helper()
	i.on.turnOn(t)
	waitUntil(t, "its agent is refused and ends", func() bool { return i.on.property(t, "nori-agent", "ActiveState") == "failed" })
	if code := i.on.property(t, "nori-agent", "ExecMainStatus"); code != fmt.Sprint(exitUnauthenticated) {
		t.Errorf("the agent exited with %s, want %d", code, exitUnauthenticated)
	}
	name := "nori-app-" + appID
	waitUntil(t, "its app runs again", func() bool { return i.on.property(t, name, "ActiveState") == "active" })
	process := i.on.property(t, name, "MainPID")

	i.join(t, i.on)
	listed := answerOf[containerList](t, i.home, "container list --machine "+i.on.system).Containers
	if at := slices.IndexFunc(listed, func(c listedContainer) bool { return c.Name == name }); at < 0 {
		t.Errorf("the list has the containers %+v, want %s", listed, name)
	} else {
		c := listed[at]
		if c.Kind != "unmanaged" {
			t.Errorf("the container is %+v, want it to be unmanaged", c)
		}
		if c.State != "running" {
			t.Errorf("the container is %+v, want it to be running", c)
		}
	}
	if now := i.on.property(t, name, "MainPID"); now != process {
		t.Errorf("the app ran as the process %s, and runs as %s since the machine joined", process, now)
	}
}

// deleteApp deletes what a forgotten machine has of an app, with the commands of the
// guide.
func (m *machine) deleteApp(t *testing.T, id string) {
	t.Helper()
	m.must(t, userSystemctl+"stop nori-app-"+id)
	m.must(t, "sudo -iu nori rm .config/containers/systemd/nori-app-"+id+".container")
	m.must(t, userSystemctl+"daemon-reload")
	m.must(t, "sudo -iu nori rm -rf .local/share/nori-apps/"+id)
}

func (m *machine) hasVolume(t *testing.T, id string) bool {
	t.Helper()
	return m.run(t, "sudo -iu nori podman volume exists nori-volume-"+id).exitCode == 0
}

type listedVolume struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// volumeOf returns the only volume of an app of the project blog.
func (i *installation) volumeOf(t *testing.T, name string) listedVolume {
	t.Helper()
	volumes := answerOf[struct {
		Volumes []listedVolume `json:"volumes"`
	}](t, i.home, "app show blog/"+name).Volumes
	if len(volumes) != 1 {
		t.Fatalf("the app %s has the volumes %+v, want one", name, volumes)
	}
	return volumes[0]
}

func TestMachineThatIsOffIsForgotten(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := &interrupted{installation: install(t, home, pair...), on: other}
	i.join(t, home)
	i.join(t, other)
	db := other.system + "-db"

	t.Run("while its project is being removed from both", func(t *testing.T) {
		r := i.startRemoval(t)
		kept := r.left(t, other)
		app := other.app(t, "db").ID
		other.turnOff(t)
		i.waitForMachine(t, other, false)
		i.waitUntilUnknown(t, r.operation)

		i.forgets(t, "blog/"+db, r.operation.ID)
		o := i.operation(t, r.operation.ID)
		if o.Result != "abandoned" {
			t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
		}
		if o.EndedAt == "" {
			t.Error("the operation did not end")
		}
		if there := r.part(t, other); there.Result != "abandoned" {
			t.Errorf("the part of %s has %s, want abandoned", other.system, there.Result)
		}
		if here := r.part(t, home); here.Result != "succeeded" {
			t.Errorf("the part of %s has %s, want succeeded", home.system, here.Result)
		}
		said := home.must(t, "nori project remove blog --yes")
		if want := "Removed the project blog\n"; !strings.HasSuffix(said, want) {
			t.Errorf("removing the project afterwards printed %q, want it to end with %q", said, want)
		}

		i.comesBack(t, app)
		if now := r.left(t, other); now != kept {
			t.Errorf("%s had this of the project:\n%s\nand has now:\n%s", other.system, kept, now)
		}
		other.deleteApp(t, app)
	})
	t.Run("while its project stays", func(t *testing.T) {
		home.must(t, "nori project create blog")
		home.must(t, home.create("web", webImage))
		create := other.create("db", databaseImage)
		home.must(t, create)
		app, volume := other.app(t, "db").ID, i.volumeOf(t, db)
		other.turnOff(t)
		i.waitForMachine(t, other, false)
		if refused := home.run(t, "nori project remove blog --yes --delete-volumes"); refused.exitCode != offline {
			t.Errorf("while the machine is off, project remove exited with %d, want %d: %s", refused.exitCode, offline, refused.stderr)
		}

		i.forgets(t, "blog/"+db, "blog/"+volume.Name)
		i.comesBack(t, app)
		home.must(t, create) // with the same name, in the same project, on the same machine
		created := i.volumeOf(t, db)
		if created.ID == volume.ID {
			t.Error("the new app has the volume of the forgotten one")
		}

		refused := home.run(t, "nori project remove blog --yes --delete-volumes")
		if refused.exitCode != notDone {
			t.Errorf("project remove exited with %d, want %d: %s", refused.exitCode, notDone, refused.stderr)
		}
		if !strings.Contains(refused.stderr, "nori-app-"+app) {
			t.Errorf("project remove printed %q, want it to say %q", refused.stderr, "nori-app-"+app)
		}
		if !other.hasVolume(t, volume.ID) {
			t.Error("project remove deleted the volume of the forgotten app, although it was refused there")
		}
		if !other.hasVolume(t, created.ID) {
			t.Error("project remove deleted the volume of the new app, although it was refused there")
		}
		other.deleteApp(t, app)
		home.must(t, "nori project remove blog --yes --delete-volumes")
		if other.hasVolume(t, created.ID) {
			t.Error("the volume of the new app is still there")
		}
		if !other.hasVolume(t, volume.ID) {
			t.Error("the volume of the forgotten app was deleted, and nobody had confirmed it")
		}
	})
}
