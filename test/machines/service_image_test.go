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
