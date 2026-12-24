package test

import (
	"slices"
	"strings"
	"testing"
)

func TestImportThatIsCancelledDuringTheDownloadsCreatesNothing(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	release := s.web.holdsDownloads()
	s.starts()
	s.waitForStep("", "downloading")
	start := len(s.admin.auditLog())

	r := s.admin.cancel(s.id)
	if r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Cancelled the operation " + s.id + ", and the project umami was not created\n"; r.stdout != want {
		t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
	}
	s.checkResults(s.admin.endedImport(s.id), "cancelled", map[string]string{"": "cancelled"})
	s.admin.checkNothingImported(s.web)
	checkEntries(t, s.admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "cancel-operation", Target: "umami", Operation: s.id, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: s.id, Result: "cancelled"},
	})

	release()
	s.starts()
	s.waitForStep("migrate", "running")
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", nil)
}

// Someone who cancels it can name the import, or the part of it that they see.
func TestImportThatIsCancelledDuringItsJobStartsNothingElse(t *testing.T) {
	t.Parallel()
	for name, cancelled := range map[string]func(o importOperation) string{
		"by its ID":            func(o importOperation) string { return o.ID },
		"by the ID of its job": func(o importOperation) string { return o.part("migrate").ID },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			s.starts()
			s.waitForStep("migrate", "running")
			s.waitForSuccess("cache")

			r := s.admin.cancel(cancelled(s.admin.importNow(s.id)))
			if r.exitCode != 0 {
				t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Cancelled the operation " + s.id + ", and the project umami was created, but not everything in it runs\n"; r.stdout != want {
				t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
			}
			s.checkResults(s.admin.endedImport(s.id), "cancelled", map[string]string{"db": "succeeded", "cache": "succeeded"})
			for name, want := range map[string]string{"db": "healthy", "migrate": "failed", "cache": "running"} {
				t.Run(name, func(t *testing.T) {
					if state := readJSON[app](s.admin.in(t), "app", "show", "umami/"+name).State; state != want {
						t.Errorf("it is %s, want %s", state, want)
					}
				})
			}
			if containers := s.web.containersOf(s.app("migrate").ID); containers != 1 {
				t.Errorf("the job had %d containers, want 1", containers)
			}
			s.checkNotStarted("web")
		})
	}
}

func TestPersonFinishesAnImportThatWasCancelled(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	if r := s.admin.cancel(s.id); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}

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

func TestImportGoesOnAsIfAJobThatSomeoneStoppedHadFailed(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	operator := signedInWith(t, s.admin.createProjectToken("operator", "operate", "umami"), s.server)

	if r := operator.change("stop", "umami/migrate"); r.exitCode != 0 {
		t.Errorf("app stop exited with %d: %s", r.exitCode, r.stderr)
	}
	o := s.admin.endedImport(s.id)
	s.checkResults(o, "failed", map[string]string{"db": "succeeded", "migrate": "failed", "web": "failed", "cache": "succeeded"})
	if want := "web: it depends on umami/migrate, which did not end well"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
	s.checkNotStarted("web")
}

func TestCancellingAnImportNeedsAdminOverTheInstallation(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	for name, token := range map[string]string{ //nolint:paralleltest // the cases share a server
		"read over the installation":    s.admin.createToken("reader", "read"),
		"operate over the installation": s.admin.createToken("operator", "operate"),
		"admin over the project":        s.admin.createProjectToken("owner", "admin", "umami"),
	} {
		t.Run(name, func(t *testing.T) {
			o := s.admin.in(t).importNow(s.id)
			client := signedInWith(t, token, s.server)
			for _, id := range []string{o.ID, o.part("migrate").ID} {
				r := client.cancel(id, "--json")
				if r.exitCode != exitDenied {
					t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitDenied)
				}
				if code := parseFailure(t, r.stderr).Code; code != "permission-denied" {
					t.Errorf("the code is %q, want permission-denied", code)
				}
			}
		})
	}
	if o := s.admin.importNow(s.id); o.Result != "running" {
		t.Errorf("the import has %s, want it to go on", o.Result)
	}
}

func TestImportCancelledWhileItsMachineIsAwayEndsWhenItIsBack(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		app, step string
		check     func(s *siteImport)
	}{
		"during the downloads": {"", "downloading", func(s *siteImport) { s.admin.checkNothingImported(s.web) }},
		"during the job":       {"migrate", "running", func(s *siteImport) { s.checkNotStarted("web") }},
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
			kill(s.agent.cmd)
			<-s.agent.exited
			s.admin.waitForMachine("web", false)

			r := s.admin.cancel(s.id)
			if r.exitCode != exitNotKnown {
				t.Errorf("operation cancel exited with %d: %s, want %d", r.exitCode, r.stderr, exitNotKnown)
			}
			if want := "The machine web does not answer. Once it is back, it is told to cancel the operation " + s.id; !strings.Contains(strings.ToLower(r.stderr), strings.ToLower(want)) {
				t.Errorf("operation cancel printed %q, want it to say %q", r.stderr, want)
			}
			release()
			s.agent = s.web.startAgent("agent")
			s.checkResults(s.admin.endedImport(s.id), "cancelled", nil)
			test.check(s)
		})
	}
}

func TestImportThatItsMachineDidNotBeginIsCancelledAtOnce(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.downloadsEverything()
	kill(s.agent.cmd)
	<-s.agent.exited
	s.admin.waitForMachine("web", false)

	if r := s.admin.cancel(s.id); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	s.checkResults(s.admin.importNow(s.id), "cancelled", nil)
	s.agent = s.web.startAgent("agent")
	s.admin.checkNothingImported(s.web)
}

func TestImportThatEndedIsNotCancelled(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	r := admin.importsCompose(site, nil, "--json")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	r = admin.cancel(parseJSON(t, r.stdout)["id"], "--json")
	if r.exitCode != exitConflict {
		t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitConflict)
	}
	checkFailureSays(t, r, "too-late-to-cancel", "it ended already, and its result is succeeded")
}

func TestCancelledImportSaysWhatItLeft(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	s.waitForSuccess("cache")
	if r := s.admin.cancel(s.id); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	r := s.admin.nori("", "operation", "watch", s.id)
	if r.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", r.exitCode, exitNotDone)
	}
	lines := strings.Split(r.stderr, "\n")
	for _, app := range []string{"cache    running", "db       running", "migrate  did not end well", "web      not started"} {
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, app) }) {
			t.Errorf("operation watch printed:\n%s\nwant a line that begins with %q", r.stderr, app)
		}
	}
	for _, want := range []string{"someone cancelled the import", "To remove what was created: nori project remove umami"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("operation watch printed:\n%s\nwant it to say %q", r.stderr, want)
		}
	}
}
