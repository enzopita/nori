package main

import (
	"slices"
	"strings"
	"testing"
)

// largeImage and otherLargeImage have many layers and thousands of files, which Linux does
// not write at once.
const (
	largeImage      = "postgres:15"
	otherLargeImage = "postgres:16"
)

// contentOf returns every file of an image, with a hash of what is in it, and every link
// and folder, as one of the users of the machine has the image. The command starts a shell
// in which that user can read them all.
func (m *machine) contentOf(t *testing.T, shell, image string) []string {
	t.Helper()
	return strings.Split(m.must(t, shell+` -c 'cd "$(podman image mount `+image+`)" && find . -type f -exec sha256sum {} + && `+
		`find . -type l -printf "%p -> %l\n" && find . -type d -printf "%p %m\n" && cd / && podman image unmount `+image+` >/dev/null'`), "\n")
}

// checkImage checks that the user nori has all the files of an image, by downloading it
// again where Nori has no part.
func (m *machine) checkImage(t *testing.T, image string) {
	t.Helper()
	image = "docker.io/library/" + image
	got := map[string]bool{}
	for _, file := range m.contentOf(t, "sudo -iu nori podman unshare sh", image) {
		got[file] = true
	}
	m.must(t, "sudo podman pull --quiet "+image)
	want := m.contentOf(t, "sudo sh", image)
	m.must(t, "sudo podman rmi "+image)
	if len(want) < 1000 {
		t.Fatalf("the image %s has only these files:\n%s", image, strings.Join(want, "\n"))
	}
	missing := slices.DeleteFunc(want, func(file string) bool { return got[file] })
	if len(missing) > 0 {
		t.Errorf("%d files of the image %s are not as the registry has them, such as:\n%s", len(missing), image, strings.Join(missing[:min(len(missing), 5)], "\n"))
	}
}

// Linux writes the files of an image up to a minute after Podman says that it has it.
func TestImageIsWholeAfterALossOfPower(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		i := interrupts(t, m, m)
		start := func(t *testing.T, command string) (started listedOperation, last func() string) {
			t.Helper()
			started = answerOf[listedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
			return started, func() string {
				steps := i.operation(t, started.ID).Steps
				if len(steps) == 0 {
					return ""
				}
				return steps[len(steps)-1].Step
			}
		}
		waitForServer := func(t *testing.T) {
			t.Helper()
			waitUntil(t, "the server answers", func() bool { return m.run(t, "nori whoami").exitCode == 0 })
			i.waitForMachine(t, m, true)
		}
		const password = " -e POSTGRES_PASSWORD=x"

		t.Run("right after Podman downloaded it", func(t *testing.T) {
			// Podman writes nothing else: the operation waits for a job, whose web server never ends.
			_, job := start(t, m.create("endless", webImage)+" --job")
			waitUntil(t, "the job runs", func() bool { return job() == "running" })
			// The agent does not come back by itself, or it could change the image before the test
			// looks at it.
			m.must(t, userSystemctl+"disable nori-agent")
			waits, waiting := start(t, m.create("waits", largeImage)+password+" --depends-on "+m.system+"-endless=ended-well")
			waitUntil(t, "the operation has the image", func() bool { return waiting() == "waiting" })
			m.losePower(t)
			m.checkImage(t, largeImage)

			m.must(t, userSystemctl+"enable --now nori-agent")
			waitForServer(t)
			i.wantEnd(t, waits, "failed")
			if reason := i.operation(t, waits.ID).Reason; !strings.Contains(reason, m.system+"-endless") {
				t.Errorf("the operation failed because %s, and not because the job was interrupted", reason)
			}
		})
		t.Run("while Podman downloads it", func(t *testing.T) {
			layers := func() []string {
				// Podman makes the folder in the first download.
				return strings.Fields(m.run(t, "sudo ls /home/nori/.local/share/containers/storage/overlay").stdout)
			}
			before := layers() // some of which Nori can still delete, with the image that no app has
			halfway, step := start(t, m.create("halfway", otherLargeImage)+password)
			waitUntil(t, "the machine has some of its layers", func() bool {
				return len(slices.DeleteFunc(layers(), func(id string) bool { return slices.Contains(before, id) })) > 4
			})
			if now := step(); now != "downloading" {
				t.Fatalf("the operation is %s, want downloading", now)
			}
			m.losePower(t)
			waitForServer(t)
			i.wantEnd(t, halfway, "succeeded")
			m.checkImage(t, otherLargeImage)
		})
	})
}

// The server and the registry are on one machine, and the apps on another. An image without
// a name is one that Podman does not find for the next container, and the app that runs with
// it goes on. The registry only has to answer for the repair.
func TestImageThatAMachineLostIsRepairedByApplying(t *testing.T) {
	home, on := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, on)
	registry := startPrivateRegistry(t, home, pair)
	home.must(t, "nori project create blog")
	if r := home.runWith(t, "nori registry add blog "+registry.host+" --user octocat", strings.NewReader(registry.password), nil); r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
	type tested struct {
		name, command string
		before        listedApp
		starts        int
	}
	web, stopped, job := &tested{name: "web", command: "restart"}, &tested{name: "stopped", command: "start"}, &tested{name: "job", command: "run"}
	all := []*tested{web, stopped, job}
	nameOf := func(a *tested) string { return "blog/" + on.system + "-" + a.name }
	show := func(t *testing.T, a *tested) listedApp {
		t.Helper()
		return answerOf[listedApp](t, home, "app show "+nameOf(a))
	}
	image := registry.host + "/owner/site:1"
	home.must(t, on.create("web", image))
	home.must(t, on.create("stopped", image)+" && nori app stop "+nameOf(stopped))
	home.must(t, on.create("job", image)+" --job --entrypoint true")

	home.must(t, "sudo -iu nori podman stop --time 0 registry")
	for _, a := range all {
		home.must(t, "nori app "+a.command+" "+nameOf(a)) // with the image of the machine alone
	}
	home.must(t, "nori app stop "+nameOf(stopped))
	for _, a := range all {
		a.before = show(t, a)
		a.starts = on.starts(t, a.before)
	}
	process := on.property(t, "nori-app-"+web.before.ID, "MainPID")
	on.must(t, "sudo -iu nori sh -c 'podman untag $(podman image inspect --format {{.Id}} "+web.before.Image+")'")

	checkSame := func(t *testing.T, a *tested) {
		t.Helper()
		now := show(t, a)
		if now.State != a.before.State {
			t.Errorf("the app %s is %s, want %s", a.name, now.State, a.before.State)
		}
		if now.Image != a.before.Image {
			t.Errorf("the app %s has the image %s, want %s", a.name, now.Image, a.before.Image)
		}
		if got := on.starts(t, a.before); got != a.starts {
			t.Errorf("systemd started the app %s %d times, want %d", a.name, got, a.starts)
		}
	}
	t.Run("refused before anything stops", func(t *testing.T) {
		for _, a := range all {
			r := home.run(t, "nori app "+a.command+" "+nameOf(a))
			want := "Podman could not read the image of " + nameOf(a) + ". To try downloading the same version again, run nori app apply " + nameOf(a) + "."
			if r.exitCode != notDone {
				t.Errorf("app %s exited with %d, want %d: %s", a.command, r.exitCode, notDone, r.stderr)
			}
			if !strings.Contains(r.stderr, want) {
				t.Errorf("app %s printed %q, want it to say %q", a.command, r.stderr, want)
			}
			checkSame(t, a)
		}
	})
	t.Run("not repaired without the registry", func(t *testing.T) {
		r := home.run(t, "nori app apply "+nameOf(web))
		if r.exitCode != notDone {
			t.Errorf("app apply exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
		}
		if !strings.Contains(r.stderr, registry.host) {
			t.Errorf("app apply printed %q, want it to say %q", r.stderr, registry.host)
		}
		checkSame(t, web)
		if now := on.property(t, "nori-app-"+web.before.ID, "MainPID"); now != process {
			t.Errorf("the app has the process %s, want %s, which never stopped", now, process)
		}
	})
	t.Run("repaired with the same version", func(t *testing.T) {
		home.must(t, "sudo -iu nori podman start registry")
		waitUntil(t, "the registry answers", func() bool {
			return home.run(t, "curl --silent --output /dev/null --write-out '%{http_code}' http://"+registry.host+"/v2/").stdout == "401"
		})
		for _, a := range []*tested{stopped, job} { // the first one repairs it for all of them
			home.must(t, "nori app apply "+nameOf(a))
			checkSame(t, a)
		}
		home.must(t, "nori app apply "+nameOf(web))
		for _, a := range all {
			starts := on.starts(t, a.before)
			home.must(t, "nori app "+a.command+" "+nameOf(a))
			if got := on.starts(t, a.before) - starts; got != 1 {
				t.Errorf("after the repair, systemd started the app %s %d times, want 1", a.name, got)
			}
			if now := show(t, a); now.Image != a.before.Image {
				t.Errorf("the app %s has the image %s, want %s", a.name, now.Image, a.before.Image)
			}
		}
	})
}
