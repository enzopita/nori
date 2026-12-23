package test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// staleJob is the job blog/migrate, which needs that blog/db is healthy. Someone replaced
// its secret while it ran, so the machine has the value from before until the job runs
// again, and gives the job its secrets and its config file again then.
type staleJob struct {
	*waiting
	job        app
	port       int // that the job opens
	traces     []string
	containers int
}

func startsStaleJob(t *testing.T) *staleJob {
	t.Helper()
	s := &staleJob{waiting: startsWaiting(t, "create", "healthy", "--ready-timeout", "1m"), port: freePort(t)}
	s.admin.createSecret("blog/PASSWORD", secretValue)
	s.job = s.admin.createdApp("blog/migrate", "--job", "--depends-on", "db=healthy", "--port", fmt.Sprintf("%d:80", s.port),
		"--file", s.admin.personFile("migrate.conf", "level = info", 0o600)+":/etc/migrate.conf",
		"-e", "A="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a")
	s.machine().holdsJobs()
	running := s.runs()
	s.admin.waitForStep(running.ID, "running")
	if r := s.admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	s.machine().endsJob(s.job.ID, 0)
	s.admin.waitForResult(running.ID, "succeeded")
	s.unit, s.traces, s.containers = s.machine().unitOfApp(s.job.ID), s.machine().traces(), s.machine().containersOf(s.job.ID)
	return s
}

func (s *staleJob) runs() appOperation {
	s.t.Helper()
	return readJSON[appOperation](s.admin, "app", "run", "blog/migrate", "--no-wait")
}

// runsUntilPodmanHas runs the job until Podman has the new value in the first one of its
// two secrets. Podman gets the other one only in another try.
func (s *staleJob) runsUntilPodmanHas() appOperation {
	s.t.Helper()
	s.machine().keepsSecretsWith(`case "${10}" in *-file-1) while [ -e "$HOME/secret.sh" ]; do sleep 0.02; done; exit 1 ;; esac`)
	started := s.runs()
	waitUntil(s.t, "Podman has the new value", func() bool { return slices.Contains(s.machine().valuesInPodman(), newSecretValue) })
	return started
}

// checkHas checks which values Podman has, and that the machine has the config file of the
// job once.
func (s *staleJob) checkHas(when string, values ...string) {
	s.t.Helper()
	if got := s.machine().valuesInPodman(); !slices.Equal(got, values) {
		s.t.Errorf("%s, Podman has the values %q, want %q", when, got, values)
	}
	if got := s.machine().filesOfApps(); !slices.Equal(got, []string{"level = info"}) {
		s.t.Errorf("%s, the machine has the config files %q, want the one of the job once", when, got)
	}
}

func (s *staleJob) checkAsBefore() {
	s.t.Helper()
	s.checkHas("after a run that did not begin", secretValue, secretValue)
	if got := s.machine().traces(); !slices.Equal(got, s.traces) {
		s.t.Errorf("the machine has %v, want %v", got, s.traces)
	}
	if got := s.machine().unitOfApp(s.job.ID); got != s.unit {
		s.t.Errorf("the unit of the job is\n%s\nwant the one from before:\n%s", got, s.unit)
	}
	if got := s.machine().containersOf(s.job.ID); got != s.containers {
		s.t.Errorf("the job had %d containers, want still %d", got, s.containers)
	}
}

// checkRunsWithNewValue checks that a run gives the job the new value, and that nothing of
// the one from before stays.
func (s *staleJob) checkRunsWithNewValue(run appOperation) {
	s.t.Helper()
	s.admin.waitForStep(run.ID, "running")
	s.checkHas("while the job runs", newSecretValue, newSecretValue)
	if got := s.machine().variablesInSecrets(s.job.ID)["A"]; got != newSecretValue {
		s.t.Errorf("the job receives %q, want the new value", got)
	}
	s.machine().endsJob(s.job.ID, 0)
	s.admin.waitForResult(run.ID, "succeeded")
	if got := s.machine().containersOf(s.job.ID); got != s.containers+1 {
		s.t.Errorf("the job had %d containers, want one more than %d", got, s.containers)
	}
	now := s.admin.jobNow()
	if now.State != "finished" {
		s.t.Errorf("the job is %s, want finished", now.State)
	}
	if len(now.Drift) != 0 {
		s.t.Errorf("the job has the drift %+v, want none", now.Drift)
	}
}

func TestRunThatDoesNotBeginLeavesNothingOfTheNewValue(t *testing.T) {
	t.Parallel()
	cancels := func(s *staleJob, id string) {
		s.t.Helper()
		if r := s.admin.cancel(id); r.exitCode != 0 {
			s.t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
		}
	}
	for name, test := range map[string]struct {
		result string
		runs   func(s *staleJob) (id string)
	}{
		"because someone cancels it before the machine has anything": {"cancelled", func(s *staleJob) string {
			release := s.machine().holdsChecks()
			id := s.runs().ID
			s.machine().waitForRecord(id, `"allowed":true`)
			cancels(s, id)
			release()
			return id
		}},
		"because someone cancels it while it waits for another app": {"cancelled", func(s *staleJob) string {
			s.machine().passesChecksOfOthers(s.db.ID)
			restart := readJSON[appOperation](s.admin, "app", "restart", "blog/db", "--no-wait")
			s.admin.waitForStep(restart.ID, "checking")
			id := s.runs().ID
			s.admin.waitForStep(id, "waiting")
			cancels(s, id)
			s.machine().checksAppsWith("true")
			s.admin.waitForResult(restart.ID, "succeeded")
			return id
		}},
		"because someone cancels it while Podman gets its secrets": {"cancelled", func(s *staleJob) string {
			id := s.runsUntilPodmanHas().ID
			cancels(s, id)
			s.machine().keepsSecretsWith("")
			return id
		}},
		"because someone cancels it while its agent is gone": {"cancelled", func(s *staleJob) string {
			id := s.runsUntilPodmanHas().ID
			kill(s.agent.cmd)
			<-s.agent.exited
			if r := s.admin.cancel(id); r.exitCode != exitNotKnown {
				s.t.Errorf("without the agent, operation cancel exited with %d, want %d: %s", r.exitCode, exitNotKnown, r.stderr)
			}
			s.machine().keepsSecretsWith("")
			s.agent = s.machine().startAgent("agent")
			return id
		}},
		"because its port is taken": {"failed", func(s *staleJob) string {
			stop := takePort(s.t, "127.0.0.1", s.port)
			id := s.runs().ID
			s.admin.waitForResult(id, "failed")
			stop()
			return id
		}},
		"because the app that it needs is stopped": {"failed", func(s *staleJob) string {
			s.admin.changed("stop", "blog/db")
			id := s.runs().ID
			s.admin.waitForResult(id, "failed")
			s.admin.changed("start", "blog/db")
			return id
		}},
		"because its unit cannot be replaced": {"failed", func(s *staleJob) string {
			units := s.machine().systemd().quadlets()
			if err := os.Chmod(units, 0o500); err != nil {
				s.t.Fatal(err)
			}
			id := s.runs().ID
			s.admin.waitForResult(id, "failed")
			if err := os.Chmod(units, 0o700); err != nil {
				s.t.Fatal(err)
			}
			return id
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startsStaleJob(t)
			s.admin.waitForResult(test.runs(s), test.result)
			s.checkAsBefore()
			s.checkRunsWithNewValue(s.runs())
		})
	}
}

func TestRunGoesOnAfterItsAgentWasKilledWhilePodmanGotTheNewValue(t *testing.T) {
	t.Parallel()
	s := startsStaleJob(t)
	run := s.runsUntilPodmanHas()
	kill(s.agent.cmd)
	<-s.agent.exited
	if got := s.machine().unitOfApp(s.job.ID); got != s.unit {
		t.Errorf("before the run began, the unit of the job is\n%s\nwant the one from before:\n%s", got, s.unit)
	}
	s.machine().keepsSecretsWith("")
	s.agent = s.machine().startAgent("agent")
	s.checkRunsWithNewValue(run)
}

// The server does not know which image the job has then, nor its unit. So only applying it, which
// says both, lets it run again.
func TestJobWhoseCreationWasAbandonedRunsWithTheNewValueOnceItIsApplied(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	backup := i.web.backUpAgent()
	started, job := i.admin.startsJobWithSecret(i.web, "create")
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.endsJob(job.ID, 0)
	i.abandons(backup)
	i.admin.waitForResult(started.ID, "abandoned")

	r := i.admin.nori("", "app", "run", "blog/migrate", "--json")
	if f := parseFailure(t, r.stderr); f.Code != "drift" {
		t.Errorf("app run exited with %d and the code %q, want drift: %s", r.exitCode, f.Code, r.stderr)
	}
	i.admin.changed("apply", "blog/migrate")
	if now := i.admin.jobNow(); !strings.Contains(now.Image, "@sha256:") {
		t.Errorf("once it is applied, the job has the image %q, want an exact one", now.Image)
	}
	next := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
	i.admin.waitForStep(next.ID, "running")
	if got := i.web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue, newSecretValue}) {
		t.Errorf("Podman has the values %q, want only the new one", got)
	}
}
