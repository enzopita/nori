package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// linesOf returns the lines of a unit that start with one of these texts.
func linesOf(unit string, starts ...string) []string {
	var found []string
	for line := range strings.Lines(unit) {
		if slices.ContainsFunc(starts, func(start string) bool { return strings.HasPrefix(line, start) }) {
			found = append(found, line)
		}
	}
	return found
}

func TestAppGoesBackToTheOptionsAndTheFilesThatItHad(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "old", 0o600)+":/x", "--memory", "64m", "--tmpfs", "/cache", "--entrypoint", "/bin/date")
	document := newTool(t, s).document("web")
	admin.changed("change", "blog/web", "--file", admin.personFile("x.conf", "new", 0o600)+":/x", "--memory", "", "--remove-tmpfs", "/cache", "--remove-entrypoint")

	admin.changed("go-back", "blog/web", "1")
	if got := newTool(t, s).document("web"); got != document {
		t.Errorf("the API shows the document %s, want %s", got, document)
	}
	if got, want := web.filesOfApps(), []string{"old"}; !slices.Equal(got, want) {
		t.Errorf("the machine has files with %q, want %q", got, want)
	}
	checkUnitHas(t, web.unitOfApp(created.ID), "PodmanArgs=--memory=67108864", "Tmpfs=/cache", `PodmanArgs="--entrypoint=[\"/bin/date\"]"`)
}

// The other part of what the app runs comes from the image, which the machine still has.
func TestAppThatGoesBackOnceRunsWhatItRan(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"with only a command":           {"--", "date"},
		"with only an empty entrypoint": {"--entrypoint", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", args...)
			runs := linesOf(web.unitOfApp(created.ID), `PodmanArgs="--entrypoint=`, "Exec=")
			if len(runs) != 2 {
				t.Fatalf("the unit says what to run in %q, want a program and its arguments", runs)
			}
			web.updatesTo(admin, version2)
			web.waitForImages(version1, version2)
			web.pullsWith("echo 'Error: connection refused' >&2; exit 125")

			admin.changed("go-back", "blog/web", "1")
			if got := linesOf(web.unitOfApp(created.ID), `PodmanArgs="--entrypoint=`, "Exec="); !slices.Equal(got, runs) {
				t.Errorf("the unit says what to run in %q, want %q", got, runs)
			}
		})
	}
}

func TestGoingBackThatIsCancelledLeavesNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "old", 0o600)+":/x", "--variable", "A=x\uffff")
	admin.changed("change", "blog/web", "--file", admin.personFile("x.conf", "new", 0o600)+":/x")
	traces, unit := web.traces(), web.unitOfApp(created.ID)
	web.keepsSecretsWith(`while [ -e "$HOME/secret.sh" ]; do sleep 0.02; done; exit 1`)
	started := readJSON[appOperation](admin, "app", "go-back", "blog/web", "1", "--no-wait")
	waitUntil(t, "the machine has the files of both", func() bool { return len(web.filesOfApps()) == 2 })

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if got, want := web.filesOfApps(), []string{"new"}; !slices.Equal(got, want) {
		t.Errorf("the machine has files with %q, want %q", got, want)
	}
	if got := web.traces(); !slices.Equal(got, traces) {
		t.Errorf("the machine has %v, want %v", got, traces)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
}

func TestOptionsOfRevisionsAreShown(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/db")
	port := freePort(t)
	admin.createdApp("blog/web", "--file", admin.personFile("a.conf", "one", 0o600)+":/a", "--file", admin.personFile("b.conf", "same", 0o600)+":/b",
		"--memory", "64m", "--port", fmt.Sprintf("%d:80", port), "--depends-on", "db", "--secret-file", "PASSWORD:/run/a")
	admin.changed("change", "blog/web", "--file", admin.personFile("a.conf", "two", 0o600)+":/a", "--file", admin.personFile("c.sh", "new", 0o700)+":/c",
		"--memory", "")

	shown := admin.nori("", "app", "revision", "show", "blog/web", "1").stdout
	for _, want := range []string{
		fmt.Sprintf("\nPorts:    127.0.0.1:%d->80\n", port),
		"\nOptions:\n  memory: 64m\n  files: /a (3 bytes)\n  files: /b (4 bytes)\n",
		"\nDepends on: db (started)\n",
		"\nFiles with secrets:\n  /run/a has PASSWORD (user 0, group 0, mode 0444)\n",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("app revision show printed\n%s\nwant it to say %q", shown, want)
		}
	}
	compared := admin.nori("", "app", "revision", "compare", "blog/web", "1", "2").stdout
	want := "- files: /a (3 bytes)\n+ files: /a (3 bytes), with another content\n+ files: /c (3 bytes, executable)\n- memory: 64m\n"
	if compared != want {
		t.Errorf("app revision compare printed\n%s\nwant\n%s", compared, want)
	}
}
