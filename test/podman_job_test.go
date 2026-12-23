package test

import (
	"crypto/rand"
	"slices"
	"strings"
	"testing"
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
func TestPodmanJobSaysHowItEnded(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	const times = 5
	for name, test := range map[string]struct { //nolint:paralleltest // the cases share a server
		image                 appImage
		result, reason, state string
	}{
		"well":   {appImage{command: []string{"end", "0", "0s"}}, "succeeded", "", "finished"},
		"broken": {appImage{command: []string{"end", "3", "0s"}}, "failed", "it ended with the exit code 3", "failed"},
		"absent": {appImage{entrypoint: "absent"}, "failed", "it ended with the exit code 127", "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			full := "blog/" + name
			started := readJSON[appOperation](admin, "app", "create", full, "--job", "--no-wait", "--image", registry.push(name, test.image))
			for ran := 1; ; ran++ {
				waitAtMost(t, operationPatience, "the job ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
				o := admin.operation(started.ID)
				if o.Result != test.result {
					t.Errorf("time %d has %s (%s), want %s", ran, o.Result, o.Reason, test.result)
				}
				if !strings.Contains(o.Reason, test.reason) {
					t.Errorf("time %d has the reason %q, want it to say %q", ran, o.Reason, test.reason)
				}
				job := readJSON[app](admin, "app", "show", full)
				if job.State != test.state {
					t.Errorf("after time %d, the job is %s, want %s", ran, job.State, test.state)
				}
				m.checkGone(name, job)
				if ran == times {
					break
				}
				started = readJSON[appOperation](admin, "app", "run", full, "--no-wait")
			}
		})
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
	if len(ran) != 4 {
		t.Errorf("the job ran for the operations %v, want four", ran)
	}
	if m.starts(job) != 4 {
		t.Errorf("the job started %d times, want 4", m.starts(job))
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
		owner, content := m.fileOf(job, "/run/secrets/key")
		if want := "1000 0 0400"; owner != want {
			t.Errorf("time %d has the secret file as %q, want %q", time, owner, want)
		}
		if content != secretValue {
			t.Errorf("time %d has %q in the secret file, want %q", time, content, secretValue)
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

// Podman does not write to the journal about a job like this one, and its container stays
// until Nori removes it.
func TestPodmanJournalSaysWhyAJobWithASecretInItsCommandDoesNotRun(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	mark := rand.Text()
	admin.createSecret("blog/CHECKED", mark)
	// It ends well only if it receives the secret in both places.
	job := admin.createdApp("blog/migrate", "--job", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}),
		"-e", "EXPECTED="+asSecret("CHECKED"), "--", "same", asSecret("CHECKED"))
	exposesSecrets(t, job.ID)
	m.checkGone("migrate", job)
	m.run("podman", append([]string{"secret", "rm"}, m.secretsOf(m.projects[0])...)...)

	if r := admin.change("run", "blog/migrate"); r.exitCode != exitNotDone {
		t.Errorf("without its secret, app run exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	waitUntil(t, "the journal says why", func() bool { return strings.Contains(m.journal(appPrefix+job.ID), "no such secret") })
	if strings.Contains(m.journalWith(job), mark) {
		t.Error("the journal has the secret")
	}
	m.checkGone("migrate", job)
	waitUntilForgotten(t, m.data)
}

func TestPodmanJobGoesOnWithoutItsAgent(t *testing.T) { //nolint:tparallel // as below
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
	for _, test := range []struct{ name, result, reason string }{ //nolint:paralleltest // the cases share a server
		{"well", "succeeded", ""},
		{"broken", "failed", "it ended with the exit code 137"},
		{"long", "succeeded", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			job, id := jobs[test.name], started[test.name].ID
			if test.name == "long" {
				if o := admin.operation(id); o.EndedAt != "" {
					t.Errorf("the operation of the job that goes on has %s (%s), want running", o.Result, o.Reason)
				}
				if container == "" {
					t.Error("the job had no container before the agent came back")
				}
				if now := m.container(job); now != container {
					t.Errorf("after the agent came back, the job has the container %q, want still %q", now, container)
				}
				m.signalsJob(job, "TERM")
			}
			waitAtMost(t, operationPatience, "the job "+test.name+" ends", func() bool { return admin.operation(id).EndedAt != "" })
			o := admin.operation(id)
			if o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
			}
			if starts := m.starts(job); starts != 1 {
				t.Errorf("the job started %d times, want 1", starts)
			}
			m.checkGone(test.name, job)
		})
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
func TestPodmanJobIsStopped(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	for name, command := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"polite": {"serve", "hello"}, // ends with 0
		"rude":   {"end", "3", "10m"},
	} {
		t.Run(name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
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
					t.Errorf("the operation that ran the job has %s (%s), want %s", o.Result, o.Reason, stop.result)
				}
				job := readJSON[app](admin, "app", "show", full)
				if job.State != "failed" {
					t.Errorf("the job that someone stopped is %s, want failed", job.State)
				}
				m.checkGone(name, job)
				started = readJSON[appOperation](admin, "app", "run", full, "--no-wait")
			}
			admin.waitForJob(started.ID)
			admin.changed("stop", full)
		})
	}
}
