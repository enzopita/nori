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
			if r.exitCode != 0 {
				t.Errorf("app %s exited with %d: %s", test.args[0], r.exitCode, r.stderr)
			}
			if r.stdout != test.printed {
				t.Errorf("app %s printed %q, want %q", test.args[0], r.stdout, test.printed)
			}
			now := admin.jobNow()
			if now.Revision.Number != 3 {
				t.Errorf("the job has the revision %d, want 3", now.Revision.Number)
			}
			if now.Revision.Tried {
				t.Error("someone tried the revision of the job")
			}
			if now.State != "finished" {
				t.Errorf("the job is %s, want finished", now.State)
			}
			if *now.LastRun != *job.LastRun {
				t.Errorf("the job has the last run %+v, want %+v", *now.LastRun, *job.LastRun)
			}
			if got := web.containersOf(job.ID); got != 1 {
				t.Errorf("the job had %d containers, want only the one of its creation", got)
			}
			checkUnitHas(t, web.unitOfApp(job.ID), `Environment="TO=1"`, "Image="+now.Image)

			admin.changed("run", "blog/migrate")
			shown := admin.jobNow()
			if !shown.Revision.Ready {
				t.Error("after it ran, the revision of the job is not ready")
			}
			if shown.State != "finished" {
				t.Errorf("after it ran, the job is %s, want finished", shown.State)
			}
		})
	}
}
