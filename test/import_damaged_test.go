package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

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

// The plan of the import goes by what the server has beside each document, so only the machine
// would need the one that is damaged.
func TestImportGoesOnWithoutAnAppWhoseDocumentIsDamaged(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	started := i.admin.startsImport(fmt.Sprintf(`services:
  db: {image: postgres}
  web: {image: nginx, ports: ["%d:80"], volumes: [pages:/pages]}
volumes: {pages: }
`, freePort(t)), nil)
	waitUntil(t, "the downloads begin", func() bool {
		return len(i.admin.importNow(started.ID).part("").Steps) != 0
	})
	changeData(t, i.data, `UPDATE documents SET content = '{' WHERE outline LIKE '%nginx%'`)
	release()

	o := i.admin.endedImport(started.ID)
	if o.Result != "failed" {
		t.Errorf("the import has %s (%s), want failed", o.Result, o.Reason)
	}
	if db := o.part("db"); db.Result != "succeeded" {
		t.Errorf("the part of the other app has %s (%s), want succeeded", db.Result, db.Reason)
	}
	web := o.part("web")
	if web.Result != "failed" {
		t.Errorf("the part of the app has %s, want failed", web.Result)
	}
	if want := "the server could not let the machine begin, and nothing changed. The log of the server says why"; web.Reason != want {
		t.Errorf("the reason is %q, want %q", web.Reason, want)
	}
	if r := i.admin.nori("", "app", "show", "umami/web", "--json"); parseFailure(t, r.stderr).Code != "app-not-found" {
		t.Errorf("app show printed %q and %q, want no app", r.stdout, r.stderr)
	}
	if volumes := i.web.keptVolumes(); len(volumes) != 0 {
		t.Errorf("the machine has the volumes %q, want none", volumes)
	}
	units := slices.DeleteFunc(i.web.traces(), func(name string) bool { return !strings.HasSuffix(name, ".container") })
	if want := []string{appPrefix + readJSON[app](i.admin, "app", "show", "umami/db").ID + ".container"}; !slices.Equal(units, want) {
		t.Errorf("the machine has the units %q, want only the one of the other app: %q", units, want)
	}
}
