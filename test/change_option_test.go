package test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// filesOfApps returns the content of each config file that the computer has for its
// apps.
func (c *computer) filesOfApps() []string {
	c.t.Helper()
	var contents []string
	folder := filepath.Join(c.home, ".local", "share", "nori-apps")
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		contents = append(contents, string(content))
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	slices.Sort(contents)
	return contents
}

func TestMachineHasOnlyTheFilesOfTheRevisionThatTheAppHas(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks    func(web *computer)
		arguments []string
		exitCode  int
		want      string
	}{
		"after a change that works": {
			func(*computer) {}, nil, 0, "new",
		},
		"after going back": {
			func(web *computer) { web.failsToRunAppsWith("BAD=1") }, []string{"--variable", "BAD=1"}, exitNotDone, "old",
		},
		"after a change that stays although the app is not ready": {
			func(web *computer) { web.failsToRunAppsWith("BAD=1") }, []string{"--variable", "BAD=1", "--stay-after-failure", "--ready-timeout", "10s"}, exitNotDone, "new",
		},
		"after a change that fails before it stops the app": {
			// Podman fails with the last thing that comes before the unit.
			func(web *computer) { web.keepsSecretsWith("echo no >&2; exit 125") }, []string{"--variable", "SECRET=a\r\nb"}, exitNotDone, "old",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createdApp("blog/web", "--file", admin.personFile("x.conf", "old", 0o600)+":/x")
			test.breaks(web)

			arguments := append([]string{"--file", admin.personFile("x.conf", "new", 0o600) + ":/x"}, test.arguments...)
			if r := admin.change("change", "blog/web", arguments...); r.exitCode != test.exitCode {
				t.Errorf("app change exited with %d, want %d: %s", r.exitCode, test.exitCode, r.stderr)
			}
			if got, want := web.filesOfApps(), []string{test.want}; !slices.Equal(got, want) {
				t.Errorf("the machine has files with %q, want %q", got, want)
			}
		})
	}
}

func TestFileThatAnAgentLeftUnfinishedGoesAway(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	// The agent stops after it wrote the unit, and before it knows that the app exists.
	release := i.web.makesSystemd("reloads-held")
	started := readJSON[appOperation](i.admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--no-wait",
		"--file", i.admin.personFile("x.conf", "whole", 0o600)+":/x")
	waitUntil(t, "the machine has the file", func() bool { return len(i.web.filesOfApps()) == 1 })
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	// It is as if something had killed the agent while it wrote the file.
	i.web.write(filepath.Join(i.web.home, ".local", "share", "nori-apps", started.AppID, started.ID, "1-1662682173"), "half", 0o600)
	i.web.startAgent("agent")

	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	if o := i.admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if got, want := i.web.filesOfApps(), []string{"whole"}; !slices.Equal(got, want) {
		t.Errorf("the machine has files with %q, want %q", got, want)
	}
}
