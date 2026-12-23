package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// heldFor is a script that starts something which keeps the output of a stand-in for Podman
// open for some seconds, also once the stand-in ended.
func heldFor(seconds int) string { return fmt.Sprintf("/bin/sleep %d &", seconds) }

// On a machine that is very busy, the end of the output can come well after the one of Podman.
func TestAppIsCreatedAlthoughTheOutputOfPodmanEndsLate(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.breaksPodmanFor(`ps\ --all\ --format\ json|image\ inspect\ *|volume\ create\ *`, heldFor(3))

	admin.createdApp("blog/web", "--volume", "data:/data")
}

// Nobody reads what these commands print, and that they ended well says that they did it.
func TestAppIsCreatedAlthoughTheOutputOfWhatPodmanDidNeverEnds(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	web.breaksPodmanFor(`secret\ create\ *|network\ create\ *|volume\ create\ *|healthcheck\ run\ *`, heldFor(60))

	admin.createdApp("blog/web", "--volume", "data:/data", "--variable", "A=x\uffff", "--health-cmd", "true")
	if got := web.valuesInPodman(); !slices.Equal(got, []string{"x\uffff"}) {
		t.Errorf("Podman has the values %q, want the one of the app", got)
	}
}

// What came until then can be only the beginning, so it is no answer, and proves nothing.
func TestAnswerOfPodmanThatDoesNotEndIsNone(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ asked, begins string }{
		"about the networks": {`network\ ls\ *`, "echo '[]'"},
		"about an image":     {`image\ inspect\ *`, "echo '['"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.breaksPodmanFor(test.asked, heldFor(60)+"\n"+test.begins+"\nexit 0")

			refused := checkFailure(t, admin.createApp("blog/web", "--image", "nginx:1.29", "--json"), "failed")
			if want := "the app blog/web was not created: " + endsUnanswered; !strings.HasPrefix(refused.Error, want) {
				t.Errorf("printed %q, want it to begin with %q", refused.Error, want)
			}
			if slices.ContainsFunc(web.askedOfPodman(), func(command string) bool { return strings.HasPrefix(command, "network create ") }) {
				t.Error("nori went on, and created the network")
			}
			if got := web.downloads(); got != 1 {
				t.Errorf("Podman was asked for %d images, want one, because nobody said that it is damaged", got)
			}
		})
	}
}

func TestLogIsReadAlthoughJournalctlKeepsItsErrorsOpen(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "one line"})
	web.write(web.systemd().journalHeld(), "", 0o600)

	r := admin.nori("", "app", "logs", "blog/web")
	if r.exitCode != 0 {
		t.Errorf("app logs exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "one line"; !strings.Contains(r.stdout, want) {
		t.Errorf("app logs printed %q, want it to say %q", r.stdout, want)
	}
}
