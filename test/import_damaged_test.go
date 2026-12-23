package test

import "testing"

// checkRuns ends the job of the import, which has to run, and checks that all of it worked
// with an image that is not damaged.
func (s *siteImport) checkRuns() {
	s.t.Helper()
	s.waitForStep("migrate", "running")
	if s.web.isDamaged(version1) {
		s.t.Error("the job runs with the damaged image")
	}
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", map[string]string{
		"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded", "cache": "succeeded",
	})
	if !s.web.hasImage(version1) {
		s.t.Error("the machine does not have the image")
	}
}

func TestImportDownloadsAgainAnImageThatPodmanCannotRead(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(s *siteImport){
		"which a download from before left": func(s *siteImport) {
			s.web.damagesImage(version1, unreadable)
			s.starts()
		},
		// The import still holds it for its apps then, and that is no reason to keep it.
		"after its downloads": func(s *siteImport) {
			s.downloadsEverything()
			s.web.damagesImage(version1, unreadable)
			s.restartsAgent()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			damage(s)
			s.checkRuns()
		})
	}
}

func TestImportGoesOnAfterItsMachineLostPowerDuringTheDownloads(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.web.holdsFlush()
	s.starts()
	waitUntil(t, "Podman downloaded an image", func() bool { return s.web.hasImage(version1) })
	s.losesPower(version1)
	s.agent = s.web.startAgent("agent")
	s.checkRuns()
}
