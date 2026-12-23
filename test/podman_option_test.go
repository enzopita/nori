package test

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// createdWith creates an app with options and returns it, on a machine of its own.
func createdWith(t *testing.T, image appImage, options ...string) (*podmanMachine, app) {
	t.Helper()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	name := m.startRegistry().push("1", image)
	return m, admin.createdApp("blog/web", append([]string{"--image", name}, options...)...)
}

// everyOption gives an app each option that checkEveryOption looks for in its container.
var everyOption = []string{
	"--user", "1000:1001", "--working-directory", "/etc", "--memory", "256m", "--cpus", "0.29", "--processes", "100", "--shm-size", "1536k",
	"--tmpfs", "/cache:size=4m,mode=700", "--tmpfs", "/other", "--ulimit", "nofile=1000:2000", "--ulimit", "core=0", "--init", "--read-only",
	"--extra-host", "db.example:10.0.0.1", "--extra-host", "six:fd00::1", "--extra-host", "machine:host-gateway",
}

// checkEveryOption checks that a container does what everyOption says. The app runs the
// command serve hello.
func (m *podmanMachine) checkEveryOption(of app) {
	m.t.Helper()
	// The first program is the one of --init, and the second one is the app, which changes
	// its own limit of open files, as every program in Go does.
	files := map[string]string{}
	for _, file := range []string{
		"/proc/2/status", "/proc/2/cwd/hosts", "/proc/1/limits", "/proc/1/cmdline", "/proc/mounts", "/etc/hosts",
		"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.swap.max", "/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/pids.max",
	} {
		files[file] = m.read(of, file)
	}
	for name, test := range map[string]struct{ file, want string }{
		"user":                     {"/proc/2/status", `(?m)^Uid:\t1000\t1000\t1000\t1000$`},
		"group":                    {"/proc/2/status", `(?m)^Gid:\t1001\t1001\t1001\t1001$`},
		"working_directory":        {"/proc/2/cwd/hosts", `\blocalhost\b`}, // which only /etc has
		"memory":                   {"/sys/fs/cgroup/memory.max", `^268435456\n$`},
		"swap":                     {"/sys/fs/cgroup/memory.swap.max", `^268435456\n$`},
		"cpus":                     {"/sys/fs/cgroup/cpu.max", `^29000 100000\n$`},
		"processes":                {"/sys/fs/cgroup/pids.max", `^100\n$`},
		"shm_size":                 {"/proc/mounts", `(?m)^shm /dev/shm tmpfs rw,.*\bsize=1536k\b`},
		"tmpfs":                    {"/proc/mounts", `(?m)^tmpfs /cache tmpfs rw,.*\bsize=4096k,mode=700\b`},
		"tmpfs of any size":        {"/proc/mounts", `(?m)^tmpfs /other tmpfs rw,`},
		"ulimits":                  {"/proc/1/limits", `(?m)^Max open files +1000 +2000 +files`},
		"ulimits of a number":      {"/proc/1/limits", `(?m)^Max core file size +0 +0 +bytes`},
		"init":                     {"/proc/1/cmdline", `^/(run|dev)/[a-z-]*init\x00--\x00/` + appProgram + `\x00serve\x00hello\x00$`},
		"read_only":                {"/proc/mounts", `(?m)^\S+ / \S+ ro,`},
		"extra_hosts":              {"/etc/hosts", `(?m)^10\.0\.0\.1\s+db\.example$`},
		"extra_hosts of IPv6":      {"/etc/hosts", `(?m)^fd00::1\s+six$`},
		"extra_hosts, the machine": {"/etc/hosts", `(?m)^[0-9a-f.:]+\s+machine$`},
	} {
		m.t.Run(name, func(t *testing.T) {
			if got := files[test.file]; !regexp.MustCompile(test.want).MatchString(got) {
				t.Errorf("%s of the app has %q, want it to match %s", test.file, got, test.want)
			}
		})
	}
}

func TestPodmanAppRunsAsItsOptionsSay(t *testing.T) {
	t.Parallel()
	// The image keeps data in one of the folders that are in memory.
	m, created := createdWith(t, appImage{command: []string{"serve", "hello"}, volume: "/other"}, everyOption...)
	m.checkEveryOption(created)
	if volumes := m.volumesOf(m.projects[0]); len(volumes) != 0 {
		t.Errorf("the machine has the volumes %q, want none", volumes)
	}
}

func TestPodmanChangeGivesOptionsAndGoingBackKeepsThem(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "of the image"}})
	conf := func(content string) string { return admin.personFile("app.conf", content, 0o600) + ":/etc/app.conf" }
	created := admin.createdApp("blog/web", "--image", image, "--file", conf("first"))

	admin.changed("change", "blog/web", slices.Concat(everyOption, []string{
		"--file", conf("second"), "--entrypoint", "/" + appProgram, "--stop-signal", "SIGINT", "--stop-timeout", "1m30s", "--", "serve", "hello",
	})...)
	changed, unit := admin.appNow(), m.unitOf(created.ID)
	check := func() {
		t.Helper()
		m.checkEveryOption(changed)
		if got, want := m.read(changed, "/etc/app.conf"), "second"; got != want {
			t.Errorf("the app reads %q in its config file, want %q", got, want)
		}
		if got, want := m.property(changed, "TimeoutStopUSec"), "2min 30s"; got != want {
			t.Errorf("systemd ends the container after %s, want %s", got, want)
		}
		if got, want := m.inspect(changed, "{{.Config.StopSignal}}"), "SIGINT"; got != want {
			t.Errorf("the signal that stops the app is %s, want %s", got, want)
		}
		files, err := filepath.Glob(filepath.Join(m.filesOf(appPrefix+changed.ID), "*"))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{changed.Revision.Operation, "last-operation.json", "written.json"} // the last two are for Nori
		slices.Sort(want)
		for i := range files {
			files[i] = filepath.Base(files[i])
		}
		if !slices.Equal(files, want) {
			t.Errorf("the machine has the files %q, want only %q", files, want)
		}
	}
	check()

	r := admin.change("change", "blog/web", "--ready-timeout", "15s", "--user", "0", "--memory", "", "--read-only=false", "--init=false",
		"--remove-tmpfs", "/cache", "--stop-signal", "", "--file", conf("third"), "--json", "--", "fail", "no such file")
	checkFailure(t, r, "undone", "went back to the revision that it had, and it runs", "with the exit code 1")
	check()
	if got := m.unitOf(created.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}

	// Quadlet writes these options in another order each time that it reads the unit.
	for range 3 {
		m.run("systemctl", "--user", "daemon-reload")
		m.run("systemctl", "--user", "restart", appPrefix+created.ID)
		m.checkDrift(admin)
	}
}

func TestPodmanAppHasTheTimeAndTheSignalToStop(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		options []string
		takes   string // the program, to stop
		want    string // exit code: 100 and the number of the signal, or 137 if Podman ended it
		limit   string // of systemd
	}{
		// Without the option, Podman waits for 10 seconds.
		"longer than usual":  {[]string{"--stop-signal", "SIGINT", "--stop-timeout", "2m"}, "11s", "102", "3min"},
		"shorter than usual": {[]string{"--stop-signal", "SIGRTMIN+3", "--stop-timeout", "1s"}, "1h", "137", "1min 1s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, created := createdWith(t, appImage{command: []string{"signal", test.takes}}, test.options...)
			show := func(property string) string {
				return strings.TrimSpace(m.run("systemctl", "--user", "show", "--value", "--property="+property, appPrefix+created.ID))
			}
			if got := show("TimeoutStopUSec"); got != test.limit {
				t.Errorf("systemd ends the container after %s, want %s", got, test.limit)
			}
			before := time.Now()
			m.run("systemctl", "--user", "stop", appPrefix+created.ID)
			if got := show("ExecMainStatus"); got != test.want {
				t.Errorf("the app ended with %s after %s, want %s", got, time.Since(before).Round(time.Second), test.want)
			}
		})
	}
}
