package test

import (
	"testing"
)

// The agent hangs up on a server that never decides about it. An import then waits for the
// next connection, as it does when the machine left.
func TestImportGoesOnAfterAServerThatWasStuck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		app, step  string // that began when the server gets stuck
		agentStops bool   // and starts again while the server is stuck
	}{
		"during the downloads":                             {"", "downloading", false},
		"during the downloads, and the agent started then": {"", "downloading", true},
		"during the job":                                   {"migrate", "running", false},
		"during the job, and the agent started then":       {"migrate", "running", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			release := func() {}
			if test.app == "" {
				release = s.web.holdsDownloads()
			}
			s.starts()
			s.waitForStep(test.app, test.step)
			part := s.admin.importNow(s.id).part(test.app).ID
			endsStep := release
			if test.app != "" {
				job := s.app(test.app).ID
				endsStep = func() { s.web.endsJob(job, 0) }
			}

			if test.agentStops {
				kill(s.agent.cmd)
				<-s.agent.exited
			}
			server := s.getsStuck(answers)
			if test.agentStops {
				s.agent = s.web.startAgentOffline()
			}
			server.waitForConnections(t, 2) // so it gave up on the server
			endsStep()
			if test.app != "" { // the end of a job is lost if the machine starts again before someone sees it
				s.web.waitForRecord(part, `"outcome"`)
			}

			s.getsBetter(server)
			s.admin.waitLongerForMachine(admissionLimit+patience, "web", true)
			if test.app == "" {
				s.waitForStep("migrate", "running")
				s.web.endsJob(s.app("migrate").ID, 0)
			}
			s.checkResults(s.admin.endedImport(s.id), "succeeded", map[string]string{
				"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded",
			})
			for _, name := range []string{"db", "migrate", "web", "cache"} {
				if containers := s.web.containersOf(s.app(name).ID); containers != 1 {
					t.Errorf("%s had %d containers, want 1", name, containers)
				}
			}
			s.checkEndedOnce(s.id)
		})
	}
}
