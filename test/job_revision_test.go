package test

import (
	"runtime"
	"testing"
)

func TestJobGetsAnotherRevisionWithoutRunning(t *testing.T) {
	t.Parallel()
	const notRun = "It did not run with it. To run it: nori app run blog/migrate\n"
	for name, test := range map[string]struct {
		before  func(admin, web *computer)
		args    []string
		printed string
	}{
		"when it goes back": {
			func(admin, _ *computer) { admin.changed("change", "blog/migrate", "--remove-variable", "TO") },
			[]string{"go-back", "blog/migrate", "1"},
			"The job blog/migrate on web went back to its revision 1, which is now also its revision 3. " + notRun + leftTheData,
		},
		"when its image has a newer version": {
			func(admin, web *computer) {
				admin.changed("change", "blog/migrate", "--variable", "FROM=1")
				web.downloadsVersion(movedDigest, runtime.GOARCH)
			},
			[]string{"update-image", "blog/migrate"},
			"The job blog/migrate on web has the newest version of nginx:1.29 now, as its revision 3. " + notRun,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			job := admin.createdApp("blog/migrate", "--job", "--variable", "TO=1")
			test.before(admin, web)

			r := admin.change(test.args[0], test.args[1], test.args[2:]...)
			if r.exitCode != 0 || r.stdout != test.printed {
				t.Errorf("app %s exited with %d and printed %q, want 0 and %q", test.args[0], r.exitCode, r.stdout, test.printed)
			}
			now := admin.jobNow()
			if now.Revision.Number != 3 || now.Revision.Tried || now.State != "finished" || *now.LastRun != *job.LastRun {
				t.Errorf("the job is %s with the revision %+v and the last run %+v, want finished as before, with the revision 3 that was not tried", now.State, now.Revision, now.LastRun)
			}
			if got := web.containersOf(job.ID); got != 1 {
				t.Errorf("the job had %d containers, want only the one of its creation", got)
			}
			checkUnitHas(t, web.unitOfApp(job.ID), `Environment="TO=1"`, "Image="+now.Image)

			admin.changed("run", "blog/migrate")
			if now := admin.jobNow(); !now.Revision.Ready || now.State != "finished" {
				t.Errorf("after it ran, the job is %s with the revision %+v, want finished, with one that was ready", now.State, now.Revision)
			}
		})
	}
}
