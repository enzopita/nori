package test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// unfinishedName matches the name that a file of Nori has until its content is whole.
var unfinishedName = regexp.MustCompile("-[0-9]+$")

// filesOfApps returns the content of each config file that the computer has for its
// apps. While an agent writes a file there or removes one, it waits and looks at all of them
// again. One that stays unfinished, because something killed the agent, fails the test.
func (c *computer) filesOfApps() []string {
	c.t.Helper()
	var contents []string
	folder := filepath.Join(c.home, ".local", "share", "nori-apps")
	waitUntil(c.t, "every file of the apps in "+folder+" is whole", func() bool {
		contents = nil
		unfinished := false
		err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
			if path == folder && errors.Is(err, fs.ErrNotExist) {
				return nil // the computer never had an app
			}
			if err != nil || entry.IsDir() || entry.Name() == "written.json" || entry.Name() == "last-operation.json" { // which are not of a person
				return err
			}
			if unfinishedName.MatchString(entry.Name()) {
				unfinished = true
				return fs.SkipAll
			}
			content, err := os.ReadFile(path)
			contents = append(contents, string(content))
			return err
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			c.t.Fatal(err)
		}
		return err == nil && !unfinished
	})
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

func TestChangeGivesTheOptionsThatItNames(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", "--memory", "256m", "--cpus", "1.5", "--init", "--read-only",
		"--tmpfs", "/tmp:size=64m,mode=1777", "--tmpfs", "/cache", "--ulimit", "nofile=1024:2048", "--ulimit", "core=0",
		"--extra-host", "db:10.0.0.1", "--extra-host", "db:fd00::1", "--extra-host", "host:host-gateway",
		"--file", admin.personFile("a", "a", 0o600)+":/etc/a", "--file", admin.personFile("b", "b", 0o600)+":/etc/b",
		"--entrypoint", "/program", "--", "one", "two")

	admin.changed("change", "blog/web", "--memory", "1g", "--init=false", "--user", "1000",
		"--tmpfs", "/tmp/:size=1m", "--tmpfs", "/new", "--ulimit", "nofile=1:2", "--extra-host", "db:10.0.0.2",
		"--file", admin.personFile("new", "c", 0o700)+":/etc/a", "--", "three")
	want := `{"image":"nginx:1.29","entrypoint":["/program"],"command":["three"],"user":"1000","memory":1073741824,"cpus":1.5,` +
		`"tmpfs":[{"folder":"/tmp","size":1048576},{"folder":"/cache"},{"folder":"/new"}],` +
		`"ulimits":[{"name":"nofile","soft":1,"hard":2},{"name":"core","soft":0,"hard":0}],"read_only":true,` +
		`"extra_hosts":[{"name":"db","address":"10.0.0.2"},{"name":"host","address":"host-gateway"}],` +
		`"files":[{"path":"/etc/a","content":"c","executable":true},{"path":"/etc/b","content":"b"}]}`
	if got := newTool(t, s).document("web"); got != want {
		t.Errorf("the API shows the document %s, want %s", got, want)
	}
}

func TestSameOptionsAgainChangeNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	file := []string{"--file", admin.personFile("a", "a", 0o600) + ":/etc/a"}
	created := admin.createdApp("blog/web", append(file, runtimeArguments...)...)

	// These are first in their lists, which have more.
	admin.changed("change", "blog/web", append(file, "--tmpfs", "/tmp:size=64m,mode=1777", "--ulimit", "nofile=1024:2048",
		"--extra-host", "db.example:10.0.0.1", "--memory", "256m")...)
	if now := admin.appNow(); now.Revision.Number != 1 {
		t.Errorf("the app has the revision %d, want the first one", now.Revision.Number)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
}

func TestChangeTakesOptionsOut(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	arguments := append([]string{"--file", admin.personFile("a", "a", 0o600) + ":/etc/a", "--entrypoint", "/program"}, runtimeArguments...)
	admin.createdApp("blog/web", append(arguments, "--", "one")...)

	admin.changed("change", "blog/web", "--user", "", "--working-directory", "", "--memory", "", "--cpus", "", "--processes", "", "--shm-size", "",
		"--stop-signal", "", "--stop-timeout", "", "--init=false", "--read-only=false", "--remove-entrypoint", "--remove-command",
		"--remove-tmpfs", "/tmp", "--remove-tmpfs", "/cache/", "--remove-ulimit", "nofile", "--remove-ulimit", "core", "--remove-file", "/etc/a",
		"--remove-extra-host", "db.example", "--remove-extra-host", "six", "--remove-extra-host", "host.docker.internal")
	if got, want := newTool(t, s).document("web"), `{"image":"nginx:1.29"}`; got != want {
		t.Errorf("the API shows the document %s, want %s", got, want)
	}
	if got := web.filesOfApps(); len(got) != 0 {
		t.Errorf("the machine has files with %q, want none", got)
	}
}

func TestOptionThatAnAppDoesNotHaveCannotBeTakenOut(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--tmpfs", "/tmp")
	for name, test := range map[string]struct {
		arguments    []string
		code, reason string
	}{
		"a user":          {[]string{"--user", ""}, "invalid-request", "has none to take out"},
		"memory":          {[]string{"--memory", ""}, "invalid-request", "has none to take out"},
		"an entrypoint":   {[]string{"--remove-entrypoint"}, "invalid-command", "no entrypoint of its own"},
		"a command":       {[]string{"--remove-command"}, "invalid-command", "no command of its own"},
		"a tmpfs":         {[]string{"--remove-tmpfs", "/other"}, "invalid-command", "--remove-tmpfs names a tmpfs"},
		"a tmpfs twice":   {[]string{"--remove-tmpfs", "/tmp", "--remove-tmpfs", "/tmp"}, "invalid-command", "--remove-tmpfs names a tmpfs"},
		"a config file":   {[]string{"--remove-file", "/x"}, "invalid-command", "--remove-file names a config file"},
		"a limit":         {[]string{"--remove-ulimit", "core"}, "invalid-command", "--remove-ulimit names a ulimit"},
		"a capability":    {[]string{"--remove-capability", "NET_ADMIN"}, "invalid-command", "--remove-capability names a capability"},
		"a host":          {[]string{"--remove-extra-host", "db"}, "invalid-command", "--remove-extra-host names an extra host"},
		"with more names": {[]string{"nginx"}, "invalid-command", "goes after --"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refused := parseFailure(t, admin.in(t).change("change", "blog/web", append(test.arguments, "--json")...).stderr)
			if refused.Code != test.code {
				t.Errorf("the code is %q, want %q", refused.Code, test.code)
			}
			if !strings.Contains(refused.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.reason)
			}
			if got := web.in(t).containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
		})
	}
}

func TestLimitThatTheMachineCannotApplyLeavesTheAppAsItWas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	unit := web.unitOfApp(created.ID)

	r := admin.change("change", "blog/web", "--ulimit", "nofile=1024:524289", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "nofile above 524288")
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
	if got := web.downloads(); got != 1 {
		t.Errorf("Podman was asked for %d images, want the one of the creation", got)
	}
}

func TestChangeOfFilesGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		step         string
		hold         func(*computer) (release func()) // while the change is in the step
		fails        bool
		result, want string // how the change ends, and the content of the only file
	}{
		"while downloading":             {"downloading", (*computer).holdsDownloads, false, "succeeded", "new"},
		"while checking":                {"starting", (*computer).holdsStarts, false, "succeeded", "new"},
		"while checking, and goes back": {"starting", (*computer).holdsStarts, true, "undone", "old"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--file", i.admin.personFile("x.conf", "old", 0o600)+":/x")
			if test.fails {
				i.web.failsToRunAppsWith("BAD=1")
			}
			release := test.hold(i.web)
			started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--file", i.admin.personFile("x.conf", "new", 0o600)+":/x",
				"--variable", "BAD=1", "--no-wait")
			i.admin.waitForStep(started.ID, test.step)
			if test.step == "starting" { // the machine also looks at the app before it begins
				letsStart := release
				release = i.web.holdsChecks()
				letsStart()
				i.admin.waitForStep(started.ID, "checking")
			}
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.startAgent("agent")

			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got, want := i.web.filesOfApps(), []string{test.want}; !slices.Equal(got, want) {
				t.Errorf("the machine has files with %q, want %q", got, want)
			}
			file := filepath.Join("nori-apps", created.ID, i.admin.appNow().Revision.Operation, "1")
			if unit := i.web.unitOfApp(created.ID); !strings.Contains(unit, file) {
				t.Errorf("the machine has the unit\n%s\nwant it to have the file %s", unit, file)
			}
		})
	}
}
