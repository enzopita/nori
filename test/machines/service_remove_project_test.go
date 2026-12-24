package main

import (
	"slices"
	"strings"
	"testing"
)

// removal is the removal of the project blog from the two machines of pair, while one of
// them, on, is in the middle of its part.
type removal struct {
	*interrupted
	project   string // its ID
	apps      []listedApp
	operation listedOperation
}

// startRemoval creates the project blog, with a database on each machine of pair, and
// starts to remove it. The database of on does not hear that it has to end, so Podman
// waits 10 seconds for it.
func (i *interrupted) startRemoval(t *testing.T) *removal {
	t.Helper()
	i.home.must(t, "nori project create blog")
	r := &removal{interrupted: i, project: answerOf[struct {
		ID string `json:"id"`
	}](t, i.home, "project show blog").ID}
	for _, m := range pair {
		i.home.must(t, m.create("db", databaseImage)+writtenVariables)
		r.apps = append(r.apps, m.app(t, "db"))
		m.checkHasProject(t, r.project)
		if !m.hasDatabaseImage(t) {
			t.Fatalf("%s does not list the image of its database", m.system)
		}
	}
	deaf := "nori-app-" + i.on.app(t, "db").ID
	process := strings.TrimSpace(i.on.must(t, "sudo -iu nori podman container inspect --format {{.State.Pid}} "+deaf))
	i.on.must(t, "sudo kill -STOP "+process)

	r.operation = answerOf[listedOperation](t, i.home, "project remove blog --yes --delete-volumes --no-wait")
	waitUntil(t, i.on.system+" is in the middle of its part", func() bool { return len(r.part(t, i.on).Steps) == 1 })
	waitUntil(t, i.home.system+" ends its part", func() bool { return r.part(t, i.home).Result == "succeeded" })
	return r
}

// listedPart is what "nori operation show" says of one machine.
type listedPart struct {
	Machine string `json:"machine"`
	Result  string `json:"result"`
	Steps   []struct {
		Step string `json:"step"`
	} `json:"steps"`
}

// part returns how the part of a machine goes.
func (r *removal) part(t *testing.T, of *machine) listedPart {
	t.Helper()
	parts := answerOf[struct {
		Parts []listedPart `json:"parts"`
	}](t, r.home, "operation show "+r.operation.ID).Parts
	at := slices.IndexFunc(parts, func(p listedPart) bool { return p.Machine == of.system })
	if at < 0 {
		t.Fatalf("the operation has the parts %+v, want one of %s", parts, of.system)
	}
	return parts[at]
}

// checkIsPartlyRemoved checks that the project has only what is left of it, and that
// nothing can be created in it.
func (r *removal) checkIsPartlyRemoved(t *testing.T) {
	t.Helper()
	left := answerOf[struct {
		State string   `json:"state"`
		Apps  []string `json:"apps"`
	}](t, r.home, "project show blog")
	if left.State != "partly-removed" {
		t.Errorf("the project is %s, want partly-removed", left.State)
	}
	if want := []string{r.on.system + "-db"}; !slices.Equal(left.Apps, want) {
		t.Errorf("the project has the apps %q, want %q", left.Apps, want)
	}
	if refused := r.home.run(t, r.home.create("late", webImage)); refused.exitCode != conflict {
		t.Errorf("creating an app in it exited with %d, want %d: %s", refused.exitCode, conflict, refused.stderr)
	}
}

// left is partsOf for the project that is removed.
func (r *removal) left(t *testing.T, of *machine) string {
	t.Helper()
	return of.partsOf(t, r.project)
}

// checkHasProject checks that a machine has something of every kind that partsOf lists.
// Without it, a later check that nothing is left could pass because it sees nothing.
func (m *machine) checkHasProject(t *testing.T, project string) {
	t.Helper()
	has := m.partsOf(t, project)
	for _, want := range []string{".container", "container ", "network ", "volume "} {
		if !strings.Contains(has, want) {
			t.Fatalf("%s has this of the project, want a unit, a container, a network and a volume:\n%s", m.system, has)
		}
	}
}

// partsOf returns what a machine has of the project with an ID, besides its secrets, one
// thing per line.
func (m *machine) partsOf(t *testing.T, project string) string {
	t.Helper()
	ofProject := " --filter label=nori.project=" + project
	return m.must(t, "sudo -iu nori sh -c '"+strings.Join([]string{ // in one line, because sudo joins them
		"cd .config/containers/systemd && grep --files-with-matches " + project + " *",
		"podman ps --all" + ofProject + ` --format "container {{.Names}}"`,
		"podman network ls" + ofProject + ` --format "network {{.Name}}"`,
		"podman volume ls" + ofProject + ` --format "volume {{.Name}}"`,
	}, "; ")+"'")
}

// hasDatabaseImage reports whether the machine has the image of the databases.
func (m *machine) hasDatabaseImage(t *testing.T) bool {
	t.Helper()
	repository, _, _ := strings.Cut(databaseImage, ":")
	return strings.Contains(m.must(t, "sudo -iu nori podman image ls --format {{.Repository}}"), repository)
}

// checkIsGone checks that neither the server nor the machines have anything of the project.
func (r *removal) checkIsGone(t *testing.T) {
	t.Helper()
	if shown := r.home.run(t, "nori project show blog"); shown.exitCode == 0 {
		t.Errorf("the server still has the project:\n%s", shown.stdout)
	}
	for _, m := range pair {
		if left := r.left(t, m); left != "" {
			t.Errorf("%s still has this of the project:\n%s", m.system, left)
		}
		secrets := m.must(t, "sudo -iu nori podman secret ls --format {{.Name}}")
		for _, app := range r.apps {
			if strings.Contains(secrets, app.ID) {
				t.Errorf("%s still has a secret of the app %s:\n%s", m.system, app.ID, secrets)
			}
		}
	}
}

func TestProjectIsRemovedFromTwoMachines(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
	})
	i := &interrupted{installation: install(t, home, pair...), on: other}
	i.join(t, home)
	i.join(t, other)
	other.startContainer(t, other.system+"-web")
	unmanaged := other.unmanaged(t)

	for _, fails := range []failure{i.connectionFails(), i.machineFails()} {
		t.Run(fails.name+" fails in the middle, and comes back", func(t *testing.T) {
			r := i.startRemoval(t)
			fails.begin(t)
			if fails.cuts {
				i.waitUntilUnknown(t, r.operation)
				r.checkIsPartlyRemoved(t)
			}
			fails.end(t)
			waitUntil(t, "the operation ends", func() bool { return i.operation(t, r.operation.ID).EndedAt != "" })
			if o := i.operation(t, r.operation.ID); o.Result != "succeeded" {
				t.Errorf("the operation ended as %s (%s), want succeeded", o.Result, o.Reason)
			}
			r.checkIsGone(t)
			for _, m := range pair {
				waitUntil(t, m.system+" has no image of the project", func() bool { return !m.hasDatabaseImage(t) })
			}
		})
	}
	t.Run("one of them does not know of it anymore, and is let in again", func(t *testing.T) {
		backup := other.backUp(t, "before-removal")
		r := i.startRemoval(t)
		other.restore(t, backup)
		waitUntil(t, "the agent is refused", func() bool { return i.refusal(t, other) == "missing-operation" })
		i.accept(t, r.operation)
		r.checkIsPartlyRemoved(t)

		said := home.must(t, "nori project remove blog --yes --delete-volumes")
		if want := "with all that it had on " + other.system + "\n"; !strings.HasSuffix(said, want) {
			t.Errorf("removing it again printed %q, want it to end with %q", said, want)
		}
		r.checkIsGone(t)
	})
	if now := other.unmanaged(t); now != unmanaged {
		t.Errorf("the container that Nori does not manage was %s, and is now %s", unmanaged, now)
	}
}
