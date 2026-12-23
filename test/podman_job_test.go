package test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// checkGone checks that a job that ended left no container, and nothing that systemd would
// start or still lists.
func (m *podmanMachine) checkGone(name string, job app) {
	m.t.Helper()
	if container := m.container(job); container != "" {
		m.t.Errorf("the job %s ended, and still has the container %q", name, container)
	}
	if state := m.property(job, "ActiveState"); state != "inactive" {
		m.t.Errorf("the service of the job %s that ended is %s, want inactive", name, state)
	}
	if unit := m.unitOf(job.ID); strings.Contains(unit, "[Install]") {
		m.t.Errorf("the job %s starts with the machine:\n%s", name, unit)
	}
}

// A container that ends at once is the hardest one to see: systemd can hear that it ended
// before it hears that it started.
func TestPodmanJobSaysHowItEnded(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	const times = 5
	for name, test := range map[string]struct {
		image                 appImage
		result, reason, state string
	}{
		"well":   {appImage{command: []string{"end", "0", "0s"}}, "succeeded", "", "finished"},
		"broken": {appImage{command: []string{"end", "3", "0s"}}, "failed", "it ended with the exit code 3", "failed"},
		"absent": {appImage{entrypoint: "absent"}, "failed", "it ended with the exit code 127", "failed"},
	} {
		full := "blog/" + name
		started := readJSON[appOperation](admin, "app", "create", full, "--job", "--no-wait", "--image", registry.push(name, test.image))
		for ran := 1; ; ran++ {
			waitAtMost(t, operationPatience, "the job ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != test.result || !strings.Contains(o.Reason, test.reason) {
				t.Errorf("time %d of the job %s has %s (%s), want %s (%s)", ran, name, o.Result, o.Reason, test.result, test.reason)
			}
			job := readJSON[app](admin, "app", "show", full)
			if job.State != test.state {
				t.Errorf("after time %d, the job %s is %s, want %s", ran, name, job.State, test.state)
			}
			m.checkGone(name, job)
			if ran == times {
				break
			}
			started = readJSON[appOperation](admin, "app", "run", full, "--no-wait")
		}
	}
}

func TestPodmanJobRunsOnlyWhenSomeoneAsks(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	job := admin.createdApp("blog/migrate", "--job", "--variable", "TO=1", "--image", m.startRegistry().push("1", appImage{command: []string{"read", "/proc/1/environ"}}))
	ran := map[string]string{job.LastRun.Operation: "TO=1"} // by operation
	runs := func(to, action string, args ...string) {
		t.Helper()
		admin.changed(action, "blog/migrate", args...)
		ran[admin.jobNow().LastRun.Operation] = to
	}
	runs("TO=1", "run")
	admin.changed("change", "blog/migrate", "--variable", "TO=2")
	if starts := m.starts(job); starts != 2 {
		t.Errorf("after a change that does not run it, the job started %d times, want 2", starts)
	}
	runs("TO=2", "run")
	runs("TO=3", "change", "--variable", "TO=3", "--run")
	if len(ran) != 4 || m.starts(job) != 4 {
		t.Errorf("the job started %d times for the operations %v, want 4 times for 4 of them", m.starts(job), ran)
	}

	for operation, want := range ran {
		var got []string
		for line := range strings.Lines(readJSON[logs](admin, "app", "logs", "blog/migrate", "--operation", operation).wrote("stdout")) {
			for variable := range strings.SplitSeq(line, "\x00") {
				if strings.HasPrefix(variable, "TO=") {
					got = append(got, variable)
				}
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("the log of one time has %q, want %q once", got, want)
		}
	}
}

// waitForJob waits until an operation runs its job, however busy the machine is.
func (c *computer) waitForJob(operation string) {
	c.t.Helper()
	waitAtMost(c.t, operationPatience, "the job runs", func() bool {
		now := c.operation(operation)
		if now.EndedAt != "" {
			c.t.Fatalf("the operation of the job ended before anyone saw it run: %s (%s)", now.Result, now.Reason)
		}
		return slices.Contains(now.steps(), "running")
	})
}

// signalsJob sends a signal to a job whose program serves. TERM makes it exit with 0, as
// if it had ended by itself.
func (m *podmanMachine) signalsJob(of app, signal string) {
	m.t.Helper()
	m.run("podman", "kill", "--signal", signal, appPrefix+of.ID)
}

func TestPodmanJobHasItsOptionsAndSecretsEachTimeThatItRuns(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	admin.createSecret("blog/KEY", secretValue)
	conf := admin.personFile("migrate.conf", "level = info", 0o600)
	started := readJSON[appOperation](admin, slices.Concat([]string{
		"app", "create", "blog/migrate", "--job", "--no-wait", "--image", image,
		"-e", "KEY=" + asSecret("KEY"), "--secret-file", "KEY:/run/secrets/key:user=1000,mode=0400", "--file", conf + ":/etc/migrate.conf", "--stop-timeout", "2m",
	}, everyOption)...)
	for time := 1; ; time++ {
		admin.waitForJob(started.ID)
		job := admin.jobNow()
		m.checkEveryOption(job)
		m.checkEnvironment(job, map[string]string{"KEY": secretValue})
		if owner, content := m.fileOf(job, "/run/secrets/key"); owner != "1000 0 0400" || content != secretValue {
			t.Errorf("time %d has the secret %q of %q in a file", time, content, owner)
		}
		if _, content := m.fileOf(job, "/etc/migrate.conf"); content != "level = info" {
			t.Errorf("time %d has the config file %q", time, content)
		}
		if limit := m.property(job, "TimeoutStopUSec"); limit != "3min" {
			t.Errorf("systemd ends the container after %s, want 3min", limit)
		}
		m.checkShowsNoSecret(job)
		m.signalsJob(job, "TERM")
		waitAtMost(t, operationPatience, "the job ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		if o := admin.operation(started.ID); o.Result != "succeeded" {
			t.Fatalf("time %d has %s (%s)", time, o.Result, o.Reason)
		}
		m.checkGone("migrate", job)
		if time == 2 {
			return
		}
		started = readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	}
}

func TestPodmanJobGoesOnWithoutItsAgent(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	started := map[string]appOperation{}
	for _, name := range []string{"well", "broken", "long"} {
		started[name] = readJSON[appOperation](admin, "app", "create", "blog/"+name, "--job", "--no-wait", "--image", image)
	}
	jobs := map[string]app{}
	for name, o := range started {
		admin.waitForJob(o.ID)
		jobs[name] = readJSON[app](admin, "app", "show", "blog/"+name)
	}
	container := m.container(jobs["long"])

	kill(agent.cmd)
	<-agent.exited
	m.signalsJob(jobs["well"], "TERM")
	m.signalsJob(jobs["broken"], "KILL")
	waitAtMost(t, operationPatience, "two of the jobs end", func() bool {
		return m.property(jobs["well"], "SubState") == "exited" && m.property(jobs["broken"], "ActiveState") == "failed"
	})
	m.startAgent("agent", "--data", agent.cmd.Args[len(agent.cmd.Args)-1])
	for _, test := range []struct{ name, result, reason string }{
		{"well", "succeeded", ""},
		{"broken", "failed", "it ended with the exit code 137"},
		{"long", "succeeded", ""},
	} {
		job, id := jobs[test.name], started[test.name].ID
		if test.name == "long" {
			if o := admin.operation(id); o.EndedAt != "" {
				t.Errorf("the operation of the job that goes on has %s (%s), want running", o.Result, o.Reason)
			}
			if now := m.container(job); container == "" || now != container {
				t.Errorf("after the agent came back, the job has the container %q, want still %q", now, container)
			}
			m.signalsJob(job, "TERM")
		}
		waitAtMost(t, operationPatience, "the job "+test.name+" ends", func() bool { return admin.operation(id).EndedAt != "" })
		if o := admin.operation(id); o.Result != test.result || !strings.Contains(o.Reason, test.reason) {
			t.Errorf("the job %s has %s (%s), want %s (%s)", test.name, o.Result, o.Reason, test.result, test.reason)
		}
		if starts := m.starts(job); starts != 1 {
			t.Errorf("the job %s started %d times, want 1", test.name, starts)
		}
		m.checkGone(test.name, job)
	}
}

func TestPodmanJobIsNotRunAgainForTheAppThatNeedsIt(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	migrating := readJSON[appOperation](admin, "app", "create", "blog/migrate", "--job", "--no-wait", "--image", image)
	admin.waitForJob(migrating.ID)
	creating := readJSON[appOperation](admin, "app", "create", "blog/web", "--depends-on", "migrate=ended-well", "--no-wait", "--image", image)
	waitAtMost(t, operationPatience, "the app waits", func() bool { return slices.Contains(admin.operation(creating.ID).steps(), "waiting") })
	if units := m.unitsOf(m.projects[0]); len(units) != 1 {
		t.Errorf("the machine has the units %v before the job ended, want only the one of the job", units)
	}
	m.signalsJob(admin.jobNow(), "TERM")
	if r := admin.operate("operation", "watch", creating.ID); r.exitCode != 0 {
		t.Fatalf("the operation exited with %d: %s", r.exitCode, r.stderr)
	}
	web, job := admin.appNow(), admin.jobNow()
	if job.State != "finished" {
		t.Errorf("the app runs, and the job is %s, want finished", job.State)
	}

	admin.changed("restart", "blog/web")
	m.run("systemctl", "--user", "stop", appPrefix+web.ID)
	m.startTogether(web) // as when the machine starts
	if state := m.property(web, "ActiveState"); state != "active" {
		t.Errorf("the app is %s, want systemd to have started it without the job", state)
	}
	if starts := m.starts(job); starts != 1 {
		t.Errorf("the job started %d times, want 1", starts)
	}
	m.checkGone("migrate", job)
}

// A job can end with 0 when something stops it, which is not the same as ending well.
func TestPodmanJobIsStopped(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	for name, command := range map[string][]string{
		"polite": {"serve", "hello"}, // ends with 0
		"rude":   {"end", "3", "10m"},
	} {
		full := "blog/" + name
		started := readJSON[appOperation](admin, "app", "create", full, "--job", "--no-wait", "--volume", name+":/data", "--image", registry.push(name, appImage{command: command}))
		for _, stop := range []struct {
			args   []string
			result string
		}{
			{[]string{"app", "stop", full}, "failed"},
			{[]string{"app", "stop", full}, "cancelled"},
			{[]string{"operation", "cancel"}, "cancelled"},
		} {
			admin.waitForJob(started.ID)
			if stop.args[0] == "operation" {
				stop.args = append(stop.args, started.ID)
			}
			if r := admin.operate(stop.args...); r.exitCode != 0 {
				t.Errorf("nori %s exited with %d: %s", strings.Join(stop.args, " "), r.exitCode, r.stderr)
			}
			if o := admin.operation(started.ID); o.Result != stop.result {
				t.Errorf("the operation that ran the job %s has %s (%s), want %s", name, o.Result, o.Reason, stop.result)
			}
			job := readJSON[app](admin, "app", "show", full)
			if job.State != "failed" {
				t.Errorf("the job %s that someone stopped is %s, want failed", name, job.State)
			}
			m.checkGone(name, job)
			started = readJSON[appOperation](admin, "app", "run", full, "--no-wait")
		}
		admin.waitForJob(started.ID)
		admin.changed("stop", full)
	}
}

// If a container ends before systemd hears which program stands for it, systemd says that the
// job ended well. This makes it happen: systemd stands still while the container runs. Every
// other test needs systemd too, so this one runs alone.
func TestPodmanJobDoesNotEndWellOnlyBecauseSystemdSaysSo(t *testing.T) { //nolint:paralleltest // see above
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	// With an app that runs, Podman has its DNS server already, for which it asks systemd.
	admin.createdApp("blog/web", "--image", registry.push("web", appImage{command: []string{"serve", "hello"}}))
	job := admin.createdApp("blog/migrate", "--job", "--image", registry.push("well", appImage{command: []string{"end", "0", "0s"}}))
	admin.changed("change", "blog/migrate", "--image", registry.push("broken", appImage{command: []string{"end", "3", "0s"}}))

	const code = "status=3" // which systemd writes in its journal once it hears of it
	for range 5 {
		heard := strings.Count(m.journal(appPrefix+job.ID), code)
		started := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
		waitAtMost(t, operationPatience, "systemd starts the container", func() bool { return hasProgram(t, "podman", appPrefix+job.ID) })
		m.withoutSystemd(func() {
			// Podman itself would wait for systemd to answer anything about the container.
			waitAtMost(t, 20*time.Second, "the container ends", func() bool {
				return !hasProgram(t, "podman", appPrefix+job.ID) && !hasProgram(t, "conmon", appPrefix+job.ID)
			})
		})
		waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		if o := admin.operation(started.ID); o.Result != "failed" || !strings.Contains(o.Reason, "it ended with the exit code 3") {
			t.Errorf("the job has %s (%s), want failed with the exit code 3", o.Result, o.Reason)
		}
		m.checkGone("migrate", job)
		if strings.Count(m.journal(appPrefix+job.ID), code) == heard {
			return
		}
	}
	t.Error("systemd heard every time how the job ended, so the test shows nothing")
}

// withoutSystemd does something while the systemd of the user stands still.
func (m *podmanMachine) withoutSystemd(do func()) {
	m.t.Helper()
	manager, err := strconv.Atoi(strings.TrimSpace(m.run("systemctl", "show", "--value", "--property=MainPID", fmt.Sprintf("user@%d.service", os.Getuid()))))
	if err != nil || manager < 2 {
		m.t.Fatalf("cannot find the systemd of the user: %d, %v", manager, err)
	}
	// If the test is killed, something else makes systemd go on.
	rescue := exec.Command("sh", "-c", fmt.Sprintf("sleep 30; kill -CONT %d", manager))
	rescue.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := errors.Join(rescue.Start(), syscall.Kill(manager, syscall.SIGSTOP)); err != nil {
		m.t.Fatal(err)
	}
	defer func() {
		if err := syscall.Kill(manager, syscall.SIGCONT); err != nil {
			m.t.Error(err)
		}
		syscall.Kill(-rescue.Process.Pid, syscall.SIGKILL) //nolint:errcheck // it can only have ended
		rescue.Wait()                                      //nolint:errcheck // it was killed
	}()
	do()
}

// hasProgram reports whether a program runs that has the name of a container in its command.
// podman runs until the container started, and conmon until the container ended.
func hasProgram(t *testing.T, program, container string) bool {
	t.Helper()
	commands, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(commands, func(file string) bool {
		content, err := os.ReadFile(file) // which is empty once the program ended
		words := strings.Split(string(content), "\x00")
		return err == nil && filepath.Base(words[0]) == program && slices.ContainsFunc(words, func(word string) bool {
			return strings.TrimPrefix(word, "--name=") == container
		})
	})
}
