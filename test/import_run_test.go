package test

import (
	"slices"
	"strings"
	"syscall"
	"testing"
)

// site is a Compose file with a database, a job that needs it, an app that needs the job,
// and an app that needs nothing.
const site = `
name: umami
services:
  db:
    image: postgres:16
    healthcheck: {test: [CMD, ready]}
  migrate:
    image: example/site:1
    command: [migrate]
    restart: "no"
    depends_on: {db: {condition: service_healthy}}
  web:
    image: example/site:1
    restart: always
    depends_on: {migrate: {condition: service_completed_successfully}}
  cache:
    image: redis:8
`

// siteImport is an import of site into the machine web.
type siteImport struct {
	*interruption
	id string // of the operation
}

// preparesSite starts a server with the machine web, where every health check passes and
// a job runs until the test ends it.
func preparesSite(t *testing.T) *siteImport {
	t.Helper()
	s := &siteImport{interruption: startsInterruption(t)}
	s.web.checksAppsWith("true")
	s.web.holdsJobs()
	return s
}

func (s *siteImport) starts() {
	s.t.Helper()
	s.id = s.admin.startsImport(site, nil).ID
}

// app returns an app of the project as it is now.
func (s *siteImport) app(name string) app {
	s.t.Helper()
	return readJSON[app](s.admin, "app", "show", "umami/"+name)
}

// waitForStep waits until the part that creates an app begins a step. An empty name is for
// the download.
func (s *siteImport) waitForStep(name, step string) {
	s.t.Helper()
	waitUntil(s.t, "the part of "+name+" begins "+step, func() bool {
		return slices.Contains(s.stepsOf(name), step)
	})
}

// waitForSuccess waits until the part that creates an app succeeded.
func (s *siteImport) waitForSuccess(name string) {
	s.t.Helper()
	waitUntil(s.t, "the part of "+name+" succeeds", func() bool { return s.admin.importNow(s.id).part(name).Result == "succeeded" })
}

func (s *siteImport) stepsOf(name string) []string {
	s.t.Helper()
	var steps []string
	for _, begun := range s.admin.importNow(s.id).part(name).Steps {
		steps = append(steps, begun.Step)
	}
	return steps
}

// checkResults compares the result of the import and of each part, by the name of its app.
func (s *siteImport) checkResults(o importOperation, result string, parts map[string]string) {
	s.t.Helper()
	if o.Result != result {
		s.t.Errorf("the import has %s (%s), want %s", o.Result, o.Reason, result)
	}
	for name, want := range parts {
		if part := o.part(name); part.Result != want {
			s.t.Errorf("the part of %q has %s (%s), want %s", name, part.Result, part.Reason, want)
		}
	}
}

// checkNotStarted fails the test if an app does not exist, or if it started.
func (s *siteImport) checkNotStarted(name string) {
	s.t.Helper()
	found := s.app(name)
	if found.State != "stopped" {
		s.t.Errorf("the app %s is %s, want stopped", name, found.State)
	}
	if containers := s.web.containersOf(found.ID); containers != 0 {
		s.t.Errorf("the app %s had %d containers, want none", name, containers)
	}
}

func TestImportStartsEachAppAfterTheOnesThatItNeeds(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	if state := s.app("db").State; state != "healthy" {
		t.Errorf("the job runs, and the database is %s, want healthy", state)
	}
	outlastsReadyLimit(t)
	if steps := s.stepsOf("web"); !slices.Equal(steps, []string{"waiting"}) {
		t.Errorf("while the job runs, the app began %q, want only to wait", steps)
	}

	s.web.endsJob(s.app("migrate").ID, 0)
	o := s.admin.endedImport(s.id)
	s.checkResults(o, "succeeded", map[string]string{"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded"})
	for name, want := range map[string]string{"db": "healthy", "migrate": "finished", "web": "running", "cache": "running"} {
		t.Run(name, func(t *testing.T) {
			if state := readJSON[app](s.admin.in(t), "app", "show", "umami/"+name).State; state != want {
				t.Errorf("it is %s, want %s", state, want)
			}
		})
	}
	var order []string
	for i := range o.Parts { //nolint:paralleltest // the cases above share a server
		order = append(order, o.Parts[i].App)
	}
	if want := []string{"", "cache", "db", "migrate", "web"}; !slices.Equal(order, want) {
		t.Errorf("the parts are in the order %q, want %q", order, want)
	}
}

func TestImportGoesOnWithoutAnAppThatIsNotReady(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.web.checksAppsWith("exit 1")
	s.starts()
	o := s.admin.endedImport(s.id)

	s.checkResults(o, "failed", map[string]string{"db": "failed", "migrate": "failed", "web": "failed", "cache": "succeeded"})
	for _, want := range []string{"db: its health check did not pass", "migrate: it depends on umami/db", "web: it depends on umami/migrate"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
		}
	}
	if state := s.app("cache").State; state != "running" {
		t.Errorf("the app that needs nothing is %s, want running", state)
	}
	s.checkNotStarted("migrate")
	s.checkNotStarted("web")
	if run := s.app("migrate").LastRun; run != nil {
		t.Errorf("the job ran: %+v", run)
	}
}

func TestPersonFinishesAnImportThatFailed(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.web.checksAppsWith("exit 1")
	s.starts()
	s.checkResults(s.admin.endedImport(s.id), "failed", nil)

	s.web.checksAppsWith("true")
	s.admin.changed("start", "umami/db")
	started := readJSON[appOperation](s.admin, "app", "run", "umami/migrate", "--no-wait")
	s.admin.waitForStep(started.ID, "running")
	s.web.endsJob(s.app("migrate").ID, 0)
	if o := s.admin.ended(started.ID); o.Result != "succeeded" {
		t.Errorf("the job has %s (%s), want succeeded", o.Result, o.Reason)
	}
	s.admin.changed("start", "umami/web")
	if state := s.app("web").State; state != "running" {
		t.Errorf("the app is %s, want running", state)
	}
}

func TestImportDoesNotStartWhatNeedsAJobThatFailed(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	s.web.endsJob(s.app("migrate").ID, 3)
	o := s.admin.endedImport(s.id)

	s.checkResults(o, "failed", map[string]string{"db": "succeeded", "migrate": "failed", "web": "failed"})
	for _, want := range []string{"migrate: it ended with the exit code 3", "web: it depends on umami/migrate, which did not end well"} {
		if !strings.Contains(o.Reason, want) {
			t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
		}
	}
	s.checkNotStarted("web")
}

func TestImportSaysWhichImagesAndVolumesItGot(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	web.keepsDataIn("/cache")
	r := admin.importsCompose(site, nil, "--json")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}

	o := admin.importNow(parseJSON(t, r.stdout)["id"])
	exact := readJSON[app](admin, "app", "show", "umami/db").Image
	part := o.part("db")
	if part.Image != exact {
		t.Errorf("the import has the image %s, want %s", part.Image, exact)
	}
	if want := "docker.io/library/postgres@sha256:"; !strings.Contains(exact, want) {
		t.Errorf("the import has the image %q, want an exact version of %q", exact, want)
	}
	want := placedVolume{ID: admin.volumeNamed("umami/db-cache").ID, Name: "db-cache", Folder: "/cache", Created: true, FromImage: true}
	if !slices.Equal(part.Volumes, []placedVolume{want}) {
		t.Errorf("the import says that db has the volumes %+v, want %+v", part.Volumes, want)
	}
	shown := admin.nori("", "operation", "show", o.ID).stdout
	for _, want := range []string{"Action:  import", "db       running     " + exact, "migrate  ended well"} {
		if !strings.Contains(shown, want) {
			t.Errorf("operation show printed:\n%s\nwant it to have %q", shown, want)
		}
	}
}

func TestInterruptedImportGoesOn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		holds     func(s *siteImport) (release func())
		app, step string // that began when the import is interrupted
		interrupt func(s *siteImport)
	}{
		"after the agent was killed during the downloads": {
			func(s *siteImport) func() { return s.web.holdsDownloads() }, "", "downloading", (*siteImport).restartsAgent,
		},
		"after the server was killed during the downloads": {
			func(s *siteImport) func() { return s.web.holdsDownloads() }, "", "downloading", (*siteImport).restartsServer,
		},
		"after the agent was killed during the job": {
			func(*siteImport) func() { return func() {} }, "migrate", "running", (*siteImport).restartsAgent,
		},
		"after the server was killed during the job": {
			func(*siteImport) func() { return func() {} }, "migrate", "running", (*siteImport).restartsServer,
		},
		"after the agent was killed while an app started": {
			func(s *siteImport) func() { return s.web.holdsStarts() }, "db", "starting", (*siteImport).restartsAgentDuringStarts,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			release := test.holds(s)
			s.starts()
			s.waitForStep(test.app, test.step)
			test.interrupt(s)
			release()

			s.waitForStep("migrate", "running")
			s.web.endsJob(s.app("migrate").ID, 0)
			o := s.admin.endedImport(s.id)
			s.checkResults(o, "succeeded", map[string]string{"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded"})
			for _, name := range []string{"db", "migrate", "web", "cache"} {
				if containers := s.web.containersOf(s.app(name).ID); containers != 1 {
					t.Errorf("%s had %d containers, want 1", name, containers)
				}
			}
		})
	}
}

// losesAgent kills the agent, and waits until the server noticed.
func (s *siteImport) losesAgent() {
	s.t.Helper()
	kill(s.agent.cmd)
	<-s.agent.exited
	s.admin.waitForMachine("web", false)
}

// restartsAgent kills the agent, and starts it again once the server noticed.
func (s *siteImport) restartsAgent() {
	s.t.Helper()
	s.losesAgent()
	s.agent = s.web.startAgent("agent")
}

// restartsAgentDuringStarts kills the agent, and starts it again while systemd still starts
// the apps that need no other one. It returns once the new agent asked for them too.
func (s *siteImport) restartsAgentDuringStarts() {
	s.t.Helper()
	starting := []string{s.app("db").ID, s.app("cache").ID}
	for _, id := range starting {
		s.web.waitForStarts(id, 1)
	}
	s.restartsAgent()
	for _, id := range starting {
		s.web.waitForStarts(id, 2)
	}
}

// restartsServer kills the server, and starts it again.
func (s *siteImport) restartsServer() {
	s.t.Helper()
	kill(s.server.cmd)
	<-s.server.exited
	s.server = s.admin.startServer("--data", s.data, "--listen", s.server.address)
	s.admin.waitForMachine("web", true)
}

// downloadsEverything stops the import once the server recorded that the images are on the
// machine, and before the machine heard which apps to create.
func (s *siteImport) downloadsEverything() {
	s.t.Helper()
	release := s.web.holdsDownloads()
	s.starts()
	s.waitForStep("", "downloading")
	releaseData := holdsData(s.t, s.data)
	release()
	s.web.waitForRecord(s.admin.importNow(s.id).part("").ID, `"outcome"`)
	s.server.waitForMessage("could not record how an operation goes") // so it has the result
	s.agent.signal(syscall.SIGSTOP)
	releaseData()
	waitUntil(s.t, "the server records the download", func() bool { return s.admin.importNow(s.id).part("").Result == "succeeded" })
}

func TestImportGoesOnIfTheMachineLeftBetweenItsParts(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.downloadsEverything()
	s.losesAgent()
	if o := s.admin.importNow(s.id); o.Result != "unknown" {
		t.Errorf("without the machine, the import has %s, want unknown", o.Result)
	}
	s.agent = s.web.startAgent("agent")

	s.waitForStep("migrate", "running")
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", map[string]string{"db": "succeeded", "migrate": "succeeded", "web": "succeeded"})
}
