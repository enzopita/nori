package test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// fileOfApp returns where the machine has the first config file of an app, which the unit
// says.
func (c *computer) fileOfApp(id string) string {
	c.t.Helper()
	found, err := filepath.Glob(filepath.Join(c.home, ".local", "share", "nori-apps", id, "*", "1"))
	if err != nil {
		c.t.Fatal(err)
	}
	if len(found) != 1 {
		c.t.Fatalf("the machine has the files %q, want one", found)
	}
	if unit := c.unitOfApp(id); !strings.Contains(unit, found[0]) {
		c.t.Fatalf("the unit does not name %s:\n%s", found[0], unit)
	}
	return found[0]
}

func TestConfigFileThatSomeoneChangedIsDrift(t *testing.T) {
	t.Parallel()
	replaces := func(file string, put func() error) error {
		if err := os.Remove(file); err != nil {
			return err
		}
		return put()
	}
	for name, test := range map[string]struct {
		change func(file string) error
		want   string
	}{
		"with a text of the same size": {func(file string) error {
			return replaces(file, func() error { return os.WriteFile(file, []byte("level=2"), 0o444) })
		}, "file-changed"},
		"with a longer text": {func(file string) error {
			return replaces(file, func() error { return os.WriteFile(file, []byte("level=100"), 0o444) })
		}, "file-changed"},
		"so that the app can run it": {func(file string) error { return os.Chmod(file, 0o555) }, "file-changed"},
		"with a pipe that never ends": {func(file string) error {
			return replaces(file, func() error { return syscall.Mkfifo(file, 0o444) })
		}, "file-changed"},
		"and deleted it":                         {os.Remove, "file-missing"},
		"and deleted all that the app has there": {func(file string) error { return os.RemoveAll(filepath.Dir(filepath.Dir(file))) }, "file-missing"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
			if len(created.Drift) != 0 {
				t.Fatalf("the new app has the drift %+v, want none", created.Drift)
			}
			file := web.fileOfApp(created.ID)
			if err := test.change(file); err != nil {
				t.Fatal(err)
			}

			drift := admin.appNow().Drift
			if len(drift) != 1 {
				t.Fatalf("the app has the drift %+v, want only %s", drift, test.want)
			}
			if drift[0].Kind != test.want {
				t.Errorf("the drift has the kind %q, want %q", drift[0].Kind, test.want)
			}
			if drift[0].File != file {
				t.Errorf("the drift has the file %q, want %q", drift[0].File, file)
			}
			if got, want := drift[0].Options, []string{"/etc/x.conf"}; !slices.Equal(got, want) {
				t.Errorf("the drift has the options %q, want %q", got, want)
			}
			r := admin.change("restart", "blog/web")
			if r.exitCode != exitConflict {
				t.Errorf("app restart exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			if !strings.Contains(r.stderr, file) {
				t.Errorf("app restart printed %q, want it to say %q", r.stderr, file)
			}

			admin.changed("apply", "blog/web")
			if drift := admin.appNow().Drift; len(drift) != 0 {
				t.Errorf("once it is applied again, the app has the drift %+v, want none", drift)
			}
			if got, want := web.filesOfApps(), []string{"level=1"}; !slices.Equal(got, want) {
				t.Errorf("once it is applied again, the machine has files with %q, want %q", got, want)
			}
			if now := web.fileOfApp(created.ID); now == file {
				t.Errorf("the app has the file %s from before, which its old container could still use", now)
			}
		})
	}
}

// Nori never writes such a comment. The server refuses what a machine says of all its apps
// if one of them has a difference without a name.
func TestCommentWithoutThePlaceOfAConfigFileHidesNoApp(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
	file := web.fileOfApp(created.ID)
	web.editsUnit(created.ID, `"place":"/etc/x.conf"`, `"place":""`)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if got, want := kindsOf(now.Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
		t.Errorf("the app has the drift %v, want %v", got, want)
	}
}
