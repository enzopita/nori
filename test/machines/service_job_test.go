package main

import (
	"reflect"
	"strings"
	"testing"
)

// listedJob is what "nori app show" says about a job.
type listedJob struct {
	listedApp
	LastRun struct {
		Operation string `json:"operation"`
		Result    string `json:"result"`
	} `json:"last_run"`
}

// jobsOf is what a test creates on one machine: two jobs, and an app that needs each one.
type jobsOf struct {
	ended, running           listedJob
	needsEnded, needsRunning listedApp
	starts                   int             // of the job that runs, until now
	operation                listedOperation // which runs that job
}

func (m *machine) job(t *testing.T, name string) listedJob {
	t.Helper()
	return answerOf[listedJob](t, m, "app show blog/"+m.system+"-"+name)
}

// starts returns how many times systemd started an app since it exists.
func (m *machine) starts(t *testing.T, of listedApp) int {
	t.Helper()
	log := m.must(t, "sudo -iu nori journalctl --user --unit nori-app-"+of.ID+" --output cat --no-pager")
	return strings.Count("\n"+log, "\nStarted nori-app-"+of.ID)
}

// createJobs creates the jobs of a machine, which end well, and the apps that need them.
func (m *machine) createJobs(t *testing.T) jobsOf {
	t.Helper()
	for _, job := range []string{"ended", "running"} {
		m.must(t, m.create(job, endsAtOnce)+" --job")
		m.must(t, m.create("needs-"+job, webImage)+" --depends-on "+m.system+"-"+job+"=ended-well")
	}
	return jobsOf{
		ended: m.job(t, "ended"), running: m.job(t, "running"),
		needsEnded: m.app(t, "needs-ended"), needsRunning: m.app(t, "needs-running"),
	}
}

// runs makes the job that runs do so until something stops it.
func (j *jobsOf) runs(t *testing.T, m *machine, command string) {
	t.Helper()
	j.operation = answerOf[listedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
	waitUntil(t, "the job runs", func() bool {
		steps := answerOf[listedOperation](t, m, "operation show "+j.operation.ID).Steps
		return len(steps) > 0 && steps[len(steps)-1].Step == "running"
	})
	m.must(t, "sudo journalctl --sync") // or a loss of power would take the last lines
	j.starts = m.starts(t, j.running.listedApp)
}

// check checks a machine that started again while the job ran.
func (j *jobsOf) check(t *testing.T, m *machine) {
	t.Helper()
	// The apps come back without Nori, and without the jobs that they need.
	for _, app := range []listedApp{j.needsEnded, j.needsRunning} {
		waitUntil(t, "the app "+app.ID+" runs on "+m.system, func() bool {
			return m.property(t, "nori-app-"+app.ID, "ActiveState") == "active"
		})
	}
	if r := m.run(t, "nori operation watch "+j.operation.ID); r.exitCode != notDone {
		t.Errorf("the operation of the job that was interrupted exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
	}
	ended := answerOf[listedOperation](t, m, "operation show "+j.operation.ID)
	if ended.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", ended.Result, ended.Reason)
	}
	if want := "its machine started again while it ran"; !strings.Contains(ended.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", ended.Reason, want)
	}
	now := m.job(t, "running")
	if now.State != "failed" {
		t.Errorf("the job that was interrupted is %s, want failed", now.State)
	}
	if now.LastRun.Operation != j.operation.ID {
		t.Errorf("the last run of the job that was interrupted is of the operation %q, want %q", now.LastRun.Operation, j.operation.ID)
	}
	shown := m.job(t, "ended")
	if !reflect.DeepEqual(shown, j.ended) {
		t.Errorf("the job that had ended is %+v, want still %+v", shown, j.ended)
	}
	if shown.State != "finished" {
		t.Errorf("the job that had ended is %s, want finished", shown.State)
	}

	// Neither what comes back nor someone who starts it again runs a job.
	for _, app := range []string{"needs-ended", "needs-running"} {
		r, want := m.run(t, "nori app restart blog/"+m.system+"-"+app), 0
		if app == "needs-running" {
			want = notDone // until its job runs again and ends well
		}
		if r.exitCode != want {
			t.Errorf("the restart of %s exited with %d, want %d: %s", app, r.exitCode, want, r.stderr)
		}
	}
	for name, job := range map[string]listedJob{"ended": j.ended, "running": j.running} {
		if state := m.property(t, "nori-app-"+job.ID, "ActiveState"); state != "inactive" {
			t.Errorf("the service of the job %s is %s, want inactive", name, state)
		}
		if left := m.must(t, "sudo -iu nori podman ps --all --quiet --filter name=^nori-app-"+job.ID+"$"); left != "" {
			t.Errorf("the job %s still has the container %s", name, left)
		}
	}
	if now := m.starts(t, j.ended.listedApp); now != 1 {
		t.Errorf("the job that had ended started %d times, want 1", now)
	}
	if now := m.starts(t, j.running.listedApp); now != j.starts {
		t.Errorf("the job that was interrupted started %d times, want still %d", now, j.starts)
	}
}

// Every system runs jobs with a systemd and a Podman of its own.
func TestJobsStayAsTheyWereAfterARestart(t *testing.T) {
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, machines[0], machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	machines[0].must(t, "nori project create blog")

	jobs := map[*machine]*jobsOf{}
	for _, m := range machines {
		jobs[m] = &jobsOf{}
	}
	step(t, "create", func(t *testing.T, m *machine) { *jobs[m] = m.createJobs(t) })
	for _, by := range []struct {
		name    string
		restart func(*machine, *testing.T)
		command func(*machine) string
	}{
		{"restart", (*machine).restart, func(m *machine) string { return m.change("running", "--image "+webImage+" --run") }},
		{"loss of power", (*machine).losePowerExceptOnFedora, func(m *machine) string { return "nori app run blog/" + m.system + "-running" }},
	} {
		step(t, "run before a "+by.name, func(t *testing.T, m *machine) { jobs[m].runs(t, m, by.command(m)) })
		step(t, by.name, func(t *testing.T, m *machine) { by.restart(m, t) })
		for _, m := range machines {
			i.waitForMachine(t, m, true)
		}
		step(t, "after the "+by.name, func(t *testing.T, m *machine) { jobs[m].check(t, m) })
	}
}

// A person stops a job from another machine than the one where it runs.
func TestJobIsStoppedBetweenMachines(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")

	var jobs jobsOf
	jobs.operation = answerOf[listedOperation](t, home, strings.TrimPrefix(other.create("job", webImage), "nori ")+" --job --no-wait")
	for _, test := range []struct{ name, command, result string }{
		{"in its creation", "", "failed"},
		{"in an operation that only runs it", "nori app run blog/" + other.system + "-job", "cancelled"},
		{"in a change", other.change("job", "-e CHANGED=1 --run"), "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.command != "" {
				jobs.operation = answerOf[listedOperation](t, home, strings.TrimPrefix(test.command, "nori ")+" --no-wait")
			}
			waitUntil(t, "the job runs", func() bool {
				steps := answerOf[listedOperation](t, home, "operation show "+jobs.operation.ID).Steps
				return len(steps) > 0 && steps[len(steps)-1].Step == "running"
			})
			home.must(t, "nori app stop blog/"+other.system+"-job")
			if ended := answerOf[listedOperation](t, home, "operation show "+jobs.operation.ID); ended.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", ended.Result, ended.Reason, test.result)
			}
			job := other.job(t, "job")
			if job.State != "failed" {
				t.Errorf("the job is %s, want failed", job.State)
			}
			if state := other.property(t, "nori-app-"+job.ID, "ActiveState"); state != "inactive" {
				t.Errorf("the service of the job is %s, want inactive", state)
			}
		})
	}
}
