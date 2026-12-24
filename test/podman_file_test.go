package test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// everyCharacter has the first characters of Unicode, with NUL and all the others that a
// unit or a terminal loses, and what Nori replaces in other options.
func everyCharacter() string {
	var text strings.Builder
	for r := range rune(0x2100) {
		text.WriteRune(r)
	}
	text.WriteString("${NAME} $${NAME} %n \\\n\r\n\uffff日本🙂")
	return text.String()
}

func TestPodmanAppReadsItsFilesAndDoesNotChangeThem(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	files := map[string]string{
		"/etc/app/every,thing=1.conf": everyCharacter(),
		"/memory/largest":             strings.Repeat("\n", largestFile), // in a folder of --tmpfs
		"/etc/hosts":                  "10.0.0.1 only\n",                 // which Podman writes otherwise
	}
	args := []string{"--image", image, "--user", "1000", "--tmpfs", "/memory", "--file", admin.personFile("script", "#!/"+appProgram+" read\n", 0o755) + ":/bin/script"}
	for path, content := range files {
		args = append(args, "--file", admin.personFile(filepath.Base(path), content, 0o600)+":"+path)
	}
	created := admin.createdApp("blog/web", args...)

	for path, want := range files {
		t.Run(path, func(t *testing.T) {
			m := m.in(t)
			if got := m.read(created, path); got != want {
				t.Errorf("the app reads %d bytes in %s, want %d", len(got), path, len(want))
			}
		})
	}
	inApp := func(user string, command ...string) (string, error) {
		return m.try("podman", append([]string{"exec", "--user", user, appPrefix + created.ID}, command...)...)
	}
	for _, user := range []string{"0", "1000"} { //nolint:paralleltest // the cases above share an app
		for _, change := range []string{"overwrite", "open"} {
			if _, err := inApp(user, "/"+appProgram, change, "/etc/hosts"); err == nil {
				t.Errorf("the user %s of the app could %s its file", user, change)
			}
		}
	}
	if got, err := inApp("1000", "/bin/script"); err != nil {
		t.Fatalf("the app cannot run its script: %v", err)
	} else if want := "#!/" + appProgram + " read\n"; got != want {
		t.Errorf("the script of the app, which prints itself, printed %q, want %q", got, want)
	}
	if _, err := inApp("0", "/etc/hosts"); err == nil {
		t.Error("the app can run a file that is not executable")
	}
}

func TestPodmanFilesOfAnAppGoWithIt(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	created := admin.createdApp("blog/web", "--image", image, "--file", admin.personFile("x", "x", 0o600)+":/x")
	folder := m.filesOf(appPrefix + created.ID)
	info, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := info.Mode().Perm(), os.FileMode(0o700); got != want {
		t.Errorf("the folder of the files has the permissions %o, want %o", got, want)
	}

	if r := admin.nori("", "app", "remove", "blog/web", "--yes"); r.exitCode != 0 {
		t.Fatalf("app remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if _, err := os.Stat(folder); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the machine still has %s: %v", folder, err)
	}
}
