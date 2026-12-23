package test

import (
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
	job := admin.createdApp("blog/migrate", "--job", "--variable", "TO=1", "--image", m.startRegistry().push("1", appImage{command: []string{"environment"}}))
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

func TestPodmanJobGoesOnWithoutItsAgent(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	started := map[string]appOperation{}
	for name, command := range map[string][]string{
		"short":  {"end", "0", "15s"},
		"broken": {"end", "3", "15s"},
		"long":   {"end", "0", "45s"},
	} {
		started[name] = readJSON[appOperation](admin, "app", "create", "blog/"+name, "--job", "--no-wait", "--image", registry.push(name, appImage{command: command}))
	}
	jobs := map[string]app{}
	for name, o := range started {
		admin.waitForStep(o.ID, "running")
		jobs[name] = readJSON[app](admin, "app", "show", "blog/"+name)
	}
	container := m.container(jobs["long"])

	kill(agent.cmd)
	<-agent.exited
	waitAtMost(t, operationPatience, "the short jobs end", func() bool {
		return m.property(jobs["short"], "SubState") == "exited" && m.property(jobs["broken"], "ActiveState") == "failed"
	})
	m.startAgent("agent", "--data", agent.cmd.Args[len(agent.cmd.Args)-1])
	admin.waitForStep(started["long"].ID, "running")
	if now := m.container(jobs["long"]); container == "" || now != container {
		t.Errorf("after the agent came back, the job has the container %q, want still %q", now, container)
	}
	for name, want := range map[string]string{"short": "succeeded", "broken": "failed", "long": "succeeded"} {
		waitAtMost(t, operationPatience, "the job "+name+" ends", func() bool { return admin.operation(started[name].ID).EndedAt != "" })
		if o := admin.operation(started[name].ID); o.Result != want {
			t.Errorf("the job %s has %s (%s), want %s", name, o.Result, o.Reason, want)
		}
		if starts := m.starts(jobs[name]); starts != 1 {
			t.Errorf("the job %s started %d times, want 1", name, starts)
		}
		m.checkGone(name, jobs[name])
	}
}

func TestPodmanJobIsNotRunAgainForTheAppThatNeedsIt(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	migrating := readJSON[appOperation](admin, "app", "create", "blog/migrate", "--job", "--no-wait", "--image", registry.push("migrate", appImage{command: []string{"end", "0", "15s"}}))
	admin.waitForStep(migrating.ID, "running")
	creating := readJSON[appOperation](admin, "app", "create", "blog/web", "--depends-on", "migrate=ended-well", "--no-wait",
		"--image", registry.push("web", appImage{command: []string{"serve", "hello"}}))
	admin.waitForStep(creating.ID, "waiting")
	if units := m.unitsOf(m.projects[0]); len(units) != 1 {
		t.Errorf("the machine has the units %v before the job ended, want only the one of the job", units)
	}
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
			admin.waitForStep(started.ID, "running")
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
		admin.waitForStep(started.ID, "running")
		admin.changed("stop", full)
	}
}
