package test

import (
	"slices"
	"strings"
	"testing"
)

func TestForgettingAMachineEndsItsImport(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		begins  func(s *siteImport)
		created bool // whether the project stays
		parts   map[string]string
	}{
		"during the downloads": {func(s *siteImport) {
			release := s.web.holdsDownloads()
			s.t.Cleanup(release)
			s.starts()
			s.waitForStep("", "downloading")
		}, false, map[string]string{"": "abandoned", "db": "cancelled", "migrate": "cancelled", "web": "cancelled", "cache": "cancelled"}},
		"between the downloads and the apps": {
			(*siteImport).downloadsEverything, true,
			map[string]string{"": "succeeded", "db": "abandoned", "migrate": "abandoned", "web": "abandoned", "cache": "abandoned"},
		},
		"during the job": {func(s *siteImport) {
			s.starts()
			s.waitForStep("migrate", "running")
			s.waitForSuccess("db")
			s.waitForSuccess("cache")
		}, true, map[string]string{"": "succeeded", "db": "succeeded", "migrate": "abandoned", "web": "abandoned", "cache": "succeeded"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			test.begins(s)
			start := len(s.admin.auditLog())

			forgotten := readJSON[forgottenMachine](s.admin, "machine", "forget", "web", "--yes")
			if want := []string{s.id}; !slices.Equal(forgotten.Operations, want) {
				t.Errorf("machine forget says that it ended the operations %q, want only the import, %q", forgotten.Operations, want)
			}
			if len(forgotten.Apps) != 4 {
				t.Errorf("machine forget says that the apps %+v left, want the 4 of the project", forgotten.Apps)
			}
			o := s.admin.importNow(s.id)
			s.checkResults(o, "abandoned", test.parts)
			if o.EndedAt == "" {
				t.Error("the import did not end")
			}
			checkEntries(t, s.admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: s.id, Result: "abandoned"},
				{User: "admin", AccessTokenName: "first", Action: "forget-machine", Target: "web", Result: "success"},
			})

			if apps := s.admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			stays := slices.ContainsFunc(s.admin.projects(), func(p project) bool { return p.Name == "umami" })
			if stays != test.created {
				t.Errorf("the project is there: %v, want %v", stays, test.created)
			}
			if !stays {
				return
			}
			if r := s.admin.removeProject("umami", "--yes"); r.exitCode != 0 {
				t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

// An import has a part for each app, and all of them are the same operation.
func TestMachineIsNotRemovedDuringAnImport(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ app, step string }{
		"during the downloads": {"", "downloading"},
		"during the job":       {"migrate", "running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := preparesSite(t)
			release := s.web.holdsDownloads()
			if test.app != "" {
				release()
			}
			s.starts()
			s.waitForStep(test.app, test.step)

			r := s.admin.nori("", "machine", "remove", "web")
			if r.exitCode != exitConflict {
				t.Errorf("machine remove exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			if named := strings.Count(r.stderr, s.id); named != 1 {
				t.Errorf("machine remove names the import %d times, want 1: %s", named, r.stderr)
			}
			release()
			s.waitForStep("migrate", "running")
			s.web.endsJob(s.app("migrate").ID, 0)
			s.checkResults(s.admin.endedImport(s.id), "succeeded", nil)
		})
	}
}
