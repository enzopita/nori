package test

import (
	"slices"
	"testing"
)

func TestImportThatPodmanCannotDoCreatesNothing(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer)
		reason string
	}{
		"while other apps run":           {func(web *computer) { web.damagesPodman() }, endsDamaged},
		"once the machine started again": {func(web *computer) { web.breaksPodman(saysDamagedLater) }, endsDamaged},
		"because a file is not readable": {func(web *computer) { web.breaksPodman(saysDenied) }, endsUnlisted},
		"although it downloads": {
			func(web *computer) { web.breaksPodmanFor(`ps\ *`, failsWith(saysDenied, 125)) }, endsUnlisted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			release := s.web.holdsDownloads()
			s.starts()
			s.waitForStep("", "downloading")
			test.breaks(s.web)
			release()

			o := s.admin.endedImport(s.id)
			s.checkResults(o, "failed", map[string]string{"": "failed", "db": "cancelled", "migrate": "cancelled", "web": "cancelled", "cache": "cancelled"})
			if o.Reason != test.reason {
				t.Errorf("the import failed because %q, want %q", o.Reason, test.reason)
			}
			s.admin.checkNothingImported(s.web)
		})
	}
}

// The images are there, and Podman was only busy when Nori asked whether it can go on.
func TestImportGoesOnIfPodmanDoesNotAnswerAfterTheDownloads(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	release := s.web.holdsDownloads()
	s.starts()
	s.waitForStep("", "downloading")
	s.web.breaksPodmanFor(`ps\ --all\ --quiet`, hangs)
	release()
	s.waitForStep("migrate", "running")
	s.web.endsJob(s.app("migrate").ID, 0)

	o := s.admin.endedImport(s.id)
	s.checkResults(o, "succeeded", map[string]string{"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded"})
}

// The machine creates no app of which Podman cannot say whether something else has its
// name, not even one that it would not start.
func TestImportSaysOfEachAppWhyPodmanFailed(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	release := s.web.holdsStarts()
	s.starts()
	s.waitForStep("db", "starting")
	s.waitForStep("cache", "starting")
	s.web.damagesPodman()
	release()

	o := s.admin.endedImport(s.id)
	s.checkResults(o, "failed", map[string]string{"": "succeeded"})
	for _, name := range []string{"db", "migrate", "web", "cache"} {
		part := o.part(name)
		if part.Result != "failed" {
			t.Errorf("the part of %s has %s (%s), want failed", name, part.Result, part.Reason)
		}
		if part.Reason != endsDamaged {
			t.Errorf("the part of %s has the reason %q, want %q", name, part.Reason, endsDamaged)
		}
	}
	var created []string
	for _, a := range s.admin.apps() {
		created = append(created, a.Name)
	}
	if want := []string{"cache", "db"}; !slices.Equal(created, want) {
		t.Errorf("the project has the apps %q, want %q", created, want)
	}
}

// endsUnseen makes the job of the import end well while Podman cannot say so. The import
// waits then, because nobody knows whether what comes next can start.
func (s *siteImport) endsUnseen() (repair func()) {
	s.t.Helper()
	s.waitForSuccess("cache")
	s.waitForStep("migrate", "running")
	repair = s.web.damagesPodman()
	s.web.endsJob(s.app("migrate").ID, 0)
	s.agent.waitForMessage("could not see whether a job ended")
	s.checkResults(s.admin.importNow(s.id), "running", map[string]string{"migrate": "running", "web": "running"})
	return repair
}

func TestImportGoesOnOncePodmanSaysHowItsJobEnded(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	repair := s.endsUnseen()
	repair()

	s.checkResults(s.admin.endedImport(s.id), "succeeded", map[string]string{"db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded"})
	if containers := s.web.containersOf(s.app("migrate").ID); containers != 1 {
		t.Errorf("the job had %d containers, want 1", containers)
	}
}

func TestImportIsCancelledWhilePodmanCannotSayHowItsJobEnded(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.endsUnseen()

	if r := s.admin.cancel(s.id); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	o := s.admin.endedImport(s.id)
	s.checkResults(o, "cancelled", map[string]string{"db": "succeeded", "cache": "succeeded", "migrate": "failed", "web": "failed"})
	if reason, want := o.part("web").Reason, endsDamaged; reason != want {
		t.Errorf("the app that waited for the job failed because %q, want %q", reason, want)
	}
}
